package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A server lasts for the session, so that later commands can use it.
func TestBackgroundCommandsEndWithTheSession(t *testing.T) {
	needsProc(t)
	for _, command := range []string{"sleep 60 & echo $!", "sleep 60 >/dev/null 2>&1 & echo $!", "setsid sleep 60 & echo $!"} {
		llm, _ := model(t, bashOf(command))
		s, _ := session(t, llm)
		out := ""
		if _, err := s.Run(context.Background(), "x", Observer{ToolEnd: func(_, o string, failed bool) {
			out = o
			if failed {
				t.Errorf("%s failed: %s", command, o)
			}
		}}); err != nil {
			t.Fatal(err)
		}
		pid, _, _ := strings.Cut(out, "\n")
		if alive(pid) != true || !strings.Contains(out, "until the session ends") && !strings.Contains(out, "when the session ends") {
			t.Errorf("%s: alive %v, output %q", command, alive(pid), out)
		}
		_ = s.Close()
		for i := 0; alive(pid) && i < 100; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		if alive(pid) {
			t.Errorf("%s: outlived the session", command)
		}
	}
}

// What a command left may end long before the session. Its group's number must
// not go to another program by then, as the session kills that group.
func TestEndedGroupKeepsItsNumber(t *testing.T) {
	needsProc(t)
	left := &groups{}
	raw, _ := json.Marshal(map[string]string{"command": "sleep 0.1 >/dev/null 2>&1 & echo $$ $!"})
	out, err := runBash(context.Background(), t.TempDir(), nil, left, raw)
	var group, child int
	if _, scanErr := fmt.Sscan(out, &group, &child); err != nil || scanErr != nil {
		t.Fatalf("%q, %v", out, err)
	}
	for i := 0; alive(fmt.Sprint(child)) && i < 100; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if syscall.Kill(-group, 0) != nil {
		t.Error("the number is free before the session ends")
	}
	_ = left.kill()
	// The system may take a moment to clear away the child, a member that has ended.
	for i := 0; syscall.Kill(-group, 0) == nil && i < 100; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if syscall.Kill(-group, 0) == nil {
		t.Error("the number is still held after the session")
	}
}

// Without a hold on its number, the group is killed while the number is still its own.
func TestGroupThatCannotBeHeldEndsAtOnce(t *testing.T) {
	needsProc(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("needs bash")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	for _, quiet := range []string{" >/dev/null 2>&1", ""} { // without it, the output stays open
		if err := os.Symlink(bash, filepath.Join(bin, "bash")); err != nil {
			t.Fatal(err)
		}
		left := &groups{}
		raw, _ := json.Marshal(map[string]string{"command": "/bin/rm '" + bin + "/bash'; /bin/sleep 60" + quiet + " & echo $!"})
		out, err := runBash(context.Background(), t.TempDir(), nil, left, raw)
		pid, _, _ := strings.Cut(out, "\n")
		for i := 0; alive(pid) && i < 100; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		if err != nil || alive(pid) || len(left.kills) != 0 || !strings.Contains(out, "was stopped") {
			t.Errorf("%q, %v, alive %v, %d kept", out, err, alive(pid), len(left.kills))
		}
	}
}

// needsProc skips a test that uses alive where that cannot work.
func needsProc(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("needs /proc")
	}
}

func alive(pid string) bool {
	state, err := os.ReadFile("/proc/" + pid + "/stat")
	return err == nil && !strings.Contains(string(state), ") Z ") && !strings.Contains(string(state), ") X ")
}
