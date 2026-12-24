package tests

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSandbox(t *testing.T) {
	t.Parallel()
	if out, err := exec.Command("bwrap", "--unshare-all", "--ro-bind", "/", "/", "true").CombinedOutput(); err != nil {
		t.Skipf("bubblewrap does not work here: %v %s", err, out)
	}
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, "reached") }))
	defer web.Close()
	fetch := "exec 3<>/dev/tcp/" + strings.Replace(strings.TrimPrefix(web.URL, "http://"), ":", "/", 1) +
		` && printf 'GET / HTTP/1.0\r\n\r\n' >&3 && cat <&3`

	// Not under /tmp, which the sandbox replaces: this must fail for being read-only.
	base, err := os.MkdirTemp(".", "sandbox-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(base) }()
	base, _ = filepath.Abs(base)
	dir := filepath.Join(base, "work")
	_ = os.Mkdir(dir, 0o755)
	bash := func(script string) string { return use("bash", map[string]any{"command": script}) }

	for _, net := range []bool{false, true} {
		m := newModel(t,
			bash("echo in > inside; echo out > ../outside"),
			bash("echo kept > /tmp/note; mkdir -p /tmp/ro/x; chmod 555 /tmp/ro"),
			bash("cat /tmp/note; ls /run | grep -v resolv | head -3; echo end-of-run"),
			bash(fetch),
			use("bash", map[string]any{"command": "(sleep 3; touch survived) & wait", "timeout_seconds": 1}),
			bash("true"), say("ok"))
		args := []string{"-p", "x", "-C", dir}
		if net {
			args = append(args, "-net")
		}
		tmp := t.TempDir()
		cmd := agenth(m, args...)
		cmd.Env = append(cmd.Env, "TMPDIR="+tmp)
		if _, stderr, err := output(cmd); err != nil {
			t.Fatal(stderr)
		}
		if _, err := os.Stat(filepath.Join(dir, "inside")); err != nil {
			t.Error(err)
		}
		if _, err := os.Stat(filepath.Join(base, "outside")); err == nil {
			t.Error("a command wrote outside the working directory")
		}
		for _, want := range []string{"Read-only file system", "kept", "killed after 1s"} {
			if !strings.Contains(m.last(), want) {
				t.Errorf("no %q in %s", want, m.last())
			}
		}
		if got := strings.Contains(m.last(), "reached"); got != net {
			t.Errorf("net %v: reached the server: %v: %s", net, got, m.last())
		}
		if left, _ := os.ReadDir(tmp); len(left) != 0 {
			t.Errorf("left behind: %v", left)
		}
	}
	time.Sleep(2500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "survived")); err == nil {
		t.Error("a timed out command lived on")
	}
}

func TestNoSandboxMeansNoRun(t *testing.T) {
	t.Parallel()
	m := newModel(t, say("ran"))
	run := func(args ...string) (string, string, error) {
		cmd := agenth(m, args...)
		cmd.Env = append(cmd.Env, "PATH="+t.TempDir())
		return output(cmd)
	}
	if _, stderr, err := run("-p", "x"); err == nil || !strings.Contains(stderr, "install the bubblewrap package, or use -no-sandbox") || m.count() != 0 {
		t.Errorf("stderr %q, err %v, %d requests", stderr, err, m.count())
	}
	if stdout, stderr, err := run("-no-sandbox", "-p", "x"); err != nil || stdout != "ran\n" {
		t.Errorf("stdout %q, stderr %q, err %v", stdout, stderr, err)
	}
}

func TestSandboxHidesProfiles(t *testing.T) {
	t.Parallel()
	if out, err := exec.Command("bwrap", "--unshare-all", "--ro-bind", "/", "/", "true").CombinedOutput(); err != nil {
		t.Skipf("bubblewrap does not work here: %v %s", err, out)
	}
	home, err := os.MkdirTemp(".", "sandbox-test-") // not under /tmp, which the sandbox replaces
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(home) }()
	home, _ = filepath.Abs(home)
	peek := use("bash", map[string]any{"command": "cat ~/.agenth/config.json; echo x > ~/.agenth/config.json; echo went-on"})
	m := newModel(t, peek, say("ok"),
		use("bash", map[string]any{"command": "rm link"}), use("bash", map[string]any{"command": "cat ../keys.json; echo tried"}), say("ok"))
	config := fmt.Sprintf(`{"profiles": {"p": {"base_url": %q, "model": "m", "api_key": "test-key"}}}`, m.URL)
	writeProfiles(t, home, config)
	work := filepath.Join(home, "work")
	_ = os.Mkdir(work, 0o755)
	run := func(dir string) (string, error) {
		cmd := agenth(m, "-profile", "p", "-p", "x", "-C", dir)
		cmd.Env = append(cmd.Env, "HOME="+home)
		_, stderr, err := output(cmd)
		return stderr, err
	}
	if stderr, err := run(work); err != nil || strings.Contains(m.last(), "test-key") || !strings.Contains(m.last(), "went-on") {
		t.Errorf("stderr %q, err %v: %s", stderr, err, m.last())
	}
	if stderr, err := run(home); err == nil || !strings.Contains(stderr, "contains your API keys") || m.count() != 2 {
		t.Errorf("home as the working directory: stderr %q, err %v", stderr, err)
	}
	// A command must not reach the keys by removing a link that leads to them.
	real, link := filepath.Join(home, "keys.json"), filepath.Join(work, "link")
	_ = os.Rename(filepath.Join(home, ".agenth", "config.json"), real)
	_ = os.Symlink(real, link)
	_ = os.Symlink(link, filepath.Join(home, ".agenth", "config.json"))
	if stderr, err := run(work); err != nil || strings.Contains(m.last(), "test-key") || !strings.Contains(m.last(), "tried") {
		t.Errorf("linked: stderr %q, err %v: %s", stderr, err, m.last())
	}
	if _, err := os.Lstat(link); err == nil {
		t.Error("the link was not removed, so nothing was tested")
	}
	if got, _ := os.ReadFile(real); string(got) != config {
		t.Errorf("a command changed the profiles: %s", got)
	}
}
