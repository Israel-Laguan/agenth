package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestCommandLimits(t *testing.T) {
	if _, err := exec.LookPath("perl"); err != nil {
		t.Skip("needs perl")
	}
	defer func(m int) { maxMemory = m }(maxMemory)
	boxes := map[string]*sandbox{"no sandbox": nil}
	if err := exec.Command("bwrap", "--unshare-all", "--ro-bind", "/", "/", "true").Run(); err == nil {
		dir := t.TempDir()
		box, err := newSandbox(context.Background(), dir, filepath.Join(dir, "none"), false)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = box.close() }()
		boxes["sandbox"] = box
	} else {
		t.Log("without bubblewrap, the limits in the sandbox are not tested")
	}
	// perl gives up at once, while bash tries to fork again for 15 seconds.
	const (
		fork = `exec perl -e 'for (1..50) { my $p = fork; die "fork: $!" unless defined $p; if (!$p) { sleep 2; exit } }'`
		grab = `exec perl -e '$x = "x" x 200_000_000; print length $x'`
	)
	for name, box := range boxes {
		dir := t.TempDir()
		if box != nil {
			dir = box.dir
		}
		run := func(command string) (string, error) {
			raw, _ := json.Marshal(map[string]string{"command": command})
			left := &groups{}
			defer func() { _ = left.kill() }()
			return runBash(context.Background(), dir, box, left, raw)
		}
		maxMemory = 4 << 20
		hard, _ := exec.Command("bash", "-c", "ulimit -Hd").Output()
		if out, err := run("ulimit -Sd; ulimit -Hd; " + grab); err != nil || !strings.HasPrefix(out, "4194304\n"+string(hard)+"200000000") {
			t.Errorf("%s: %q, %v", name, out, err)
		}
		if out, err := run(fork); err != nil {
			t.Errorf("%s: 50 processes: %q, %v", name, out, err)
		}
		if _, err := run("echo; nope"); err == nil || !strings.Contains(err.Error(), "127") || strings.Contains(err.Error(), "limit") {
			t.Errorf("%s: an ordinary failure: %v", name, err)
		}
		// The script itself is as it was, up to its line numbers.
		if out, _ := run("echo \"$0 $# $LINENO\"\necho $LINENO"); out != "bash 0 1\n2\n" {
			t.Errorf("%s: %q", name, out)
		}
		maxMemory = 100 << 10
		if out, err := run(grab); err == nil || !strings.Contains(err.Error(), "memory limit of 100 MiB") {
			t.Errorf("%s: 200 MB: %q, %v", name, out, err)
		}
		if out, err := run("ulimit -Sd hard; " + grab); err != nil {
			t.Errorf("%s: a raised limit: %q, %v", name, out, err)
		}
		maxMemory = 4 << 20
		// Other programs start and end threads between two looks at their number.
		out, _ := run("ulimit -Su")
		got, _ := strconv.Atoi(strings.TrimSpace(out))
		argv := limited("")
		want, _ := strconv.Atoi(argv[len(argv)-1])
		low, high := want-2000, want+2000
		inherited, _ := exec.Command("bash", "-c", "ulimit -Su").Output()
		if n, err := strconv.Atoi(strings.TrimSpace(string(inherited))); err == nil { // or "unlimited"
			low, high = min(low, n), min(high, n)
		}
		if got < low || got > high {
			t.Errorf("%s: a limit of %q processes, want %d to %d", name, out, low, high)
		}
		if out, err := run("ulimit -Su 20; " + fork); err == nil || !strings.Contains(err.Error(), "limit on processes") {
			t.Errorf("%s: 50 processes with a limit of 20: %q, %v", name, out, err)
		}
	}
}

func TestLowerLimitStays(t *testing.T) {
	argv := limited("ulimit -Sd")
	out, err := exec.Command("bash", append([]string{"-c", `ulimit -Sd 1000000; exec "$@"`, "bash"}, argv...)...).CombinedOutput()
	if err != nil || string(out) != "1000000\n" {
		t.Errorf("%q, %v", out, err)
	}
}

// What programs said when they ran into the limits.
func TestExplainLimit(t *testing.T) {
	failed := errors.New("exit status 1")
	for output, want := range map[string]string{
		"bash: fork: Resource temporarily unavailable":                                      "processes",
		"BlockingIOError: [Errno 11] Resource temporarily unavailable":                      "processes",
		"runtime: failed to create new OS thread (have 5 already; errno=11)":                "processes",
		"fork/exec /bin/true: resource temporarily unavailable":                             "processes",
		"Assertion failed: (0) == (uv_thread_create(t.get(), start_thread, this))":          "processes",
		"Error: spawn /bin/sh EAGAIN":                                                       "processes",
		"MemoryError":                                                                       "memory",
		"bash: xrealloc: cannot allocate 18446744071562068096 bytes":                        "memory",
		"# Fatal process out of memory: Failed to reserve virtual memory for CodeRange":     "memory",
		"# There is insufficient memory for the Java Runtime Environment to continue.":      "memory",
		"fatal error: runtime: out of memory":                                               "memory",
		"FATAL ERROR: Reached heap limit Allocation failed - JavaScript heap out of memory": "",
		"read: Resource temporarily unavailable":                                            "",
		"--- FAIL: TestMemory":                                                              "",
	} {
		got := explainLimit(failed, output)
		if !errors.Is(got, failed) || want == "" && got != failed || !strings.Contains(got.Error(), want) {
			t.Errorf("%s: %v, want %q", output, got, want)
		}
	}
}
