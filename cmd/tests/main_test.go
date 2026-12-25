package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Israel-Laguan/agenth/cmd"
)

// The test binary doubles as agenth itself and as an MCP server.
func TestMain(m *testing.M) {
	switch os.Getenv("AGENTH_TEST_AS") {
	case "agenth":
		_ = os.Setenv("AGENTH_TEST_AS", "")
		cmd.Main()
		os.Exit(0)
	case "mcp":
		_ = echoServer().Run(context.Background(), &mcp.StdioTransport{})
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestPromptRunsToolsAndPrintsOnlyTheReply(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	m := newModel(t, "503",
		use("write_file", map[string]any{"path": "sub/a.txt", "content": "hello"}),
		use("read_file", map[string]any{"path": "../outside"}),
		use("bash", map[string]any{"command": `cat sub/a.txt; echo " key:$AGENTH_API_KEY."; exit 3`}),
		say("too early"), use("bash", map[string]any{"command": "true"}), say("all done"))
	stdout, stderr, err := output(agenth(m, "-no-sandbox", "-p", "do it", "-C", dir))
	if err != nil || stdout != "all done\n" {
		t.Fatalf("stdout %q, stderr %q, err %v", stdout, stderr, err)
	}
	for _, want := range []string{"agenth: working (model fake)\nagenth: model API: 503 Service Unavailable: busy; trying again in 1s\nagenth: model: ",
		"s, 3 tokens in, 2 out\n", `agenth: write_file {"content":"hello","path":"sub/a.txt"}` + "\n", "agenth: read_file failed after ",
		`hello key:.\n\nerror: exit status 3"`, "\nagenth: done (6 turns, 30 tokens)\n"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr %q lacks %q", stderr, want)
		}
	}
	for _, want := range []string{"wrote 5 bytes", "path escapes", "hello key:.", "exit status 3", "Your last command failed", "Nobody can answer questions"} {
		if !strings.Contains(m.last(), want) {
			t.Errorf("tool results lack %q: %s", want, m.last())
		}
	}
}

func TestFilePromptWithMCPOverStdioAndHTTP(t *testing.T) {
	t.Parallel()
	var auth string
	handler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		auth = r.Header.Get("X-Token")
		return echoServer()
	}, nil)
	web := httptest.NewServer(handler)
	defer web.Close()
	dir := t.TempDir()
	task, cfg := filepath.Join(dir, "task.md"), filepath.Join(dir, "mcp.json")
	conf, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{
		"local": map[string]any{"command": os.Args[0], "env": map[string]string{"AGENTH_TEST_AS": "mcp"}},
		"web":   map[string]any{"url": web.URL, "headers": map[string]string{"X-Token": "tok"}},
	}})
	_ = os.WriteFile(task, []byte("task from file"), 0o600)
	_ = os.WriteFile(cfg, conf, 0o600)

	m := newModel(t, use("local__echo_it", map[string]any{"text": "one"}), use("web__echo_it", map[string]any{"text": "two"}), say("ok"))
	stdout, stderr, err := output(agenth(m, "-no-sandbox", "-f", task, "-mcp", cfg, "-C", dir))
	if err != nil || stdout != "ok\n" {
		t.Fatalf("stdout %q, stderr %q, err %v", stdout, stderr, err)
	}
	for _, want := range []string{"task from file", `echo:one key:\n`, "echo:two", `"additionalProperties":false`} {
		if !strings.Contains(m.last(), want) {
			t.Errorf("request lacks %q: %s", want, m.last())
		}
	}
	if auth != "tok" {
		t.Errorf("MCP header = %q", auth)
	}
}

func TestStartupErrors(t *testing.T) {
	t.Parallel()
	m := newModel(t)
	for want, args := range map[string][]string{
		"use -p or -f, not both":  {"-p", "x", "-f", "y"},
		"the prompt is empty":     {"-p", " "},
		"flag provided but":       {"-nope"},
		"no reply scripted":       {"-no-sandbox", "-p", "x"},
		"no such file":            {"-f", "/does/not/exist"},
		"unexpected argument":     {"hello"},
		"-C needs -p or -f: over": {"-C", "/"},
		"cannot go with":          {"-net", "-no-sandbox", "-p", "x"},
		"over ACP there is no":    {"-net"},
		"-require-change needs":   {"-require-change"},
		"directory cannot be /":   {"-p", "x", "-C", "/"},
	} {
		stdout, stderr, err := output(agenth(m, args...))
		if err == nil || stdout != "" || !strings.Contains(stderr, want) {
			t.Errorf("%v: stdout %q, stderr %q, err %v; want %q", args, stdout, stderr, err, want)
		}
	}
	stdout, _, err := output(agenth(m, "-h"))
	if err != nil || !strings.HasPrefix(stdout, "agenth - ") || !strings.HasSuffix(stdout, "the parent is asked first.\n") {
		t.Errorf("-h printed %q, err %v", stdout, err)
	}
	for _, name := range strings.Fields(`-p -f -profile -model -C -mcp -net -no-sandbox -require-change -version -h
		AGENTH_MODEL AGENTH_API_KEY AGENTH_BASE_URL AGENTH_CONTEXT_TOKENS AGENTH_RUN_TOKENS AGENTH_RUN_SECONDS AGENTH_PASS_ENV`) {
		if !slices.Contains(strings.Fields(stdout), name) {
			t.Errorf("-h does not explain %s", name)
		}
	}
	if stdout, _, err := output(agenth(m, "-version")); err != nil || stdout != "agenth dev\n" {
		t.Errorf("-version printed %q, err %v", stdout, err)
	}
}

func TestEditsNeverLoseText(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	small, big := filepath.Join(dir, "small"), filepath.Join(dir, "big")
	bigText := strings.Repeat("0123456789", 4000) + "the end"
	_ = os.WriteFile(small, []byte("one two two aaa"), 0o755)
	_ = os.WriteFile(big, []byte(bigText), 0o600)
	edit := func(path, from, to string) string {
		return use("edit_file", map[string]any{"path": path, "old": from, "new": to})
	}
	m := newModel(t,
		edit("small", "one", "1"), edit("small", "two", "2"), edit("small", "aa", "b"), edit("small", "none", "x"), edit("small", "", "x"),
		edit("../small", "one", "x"),
		use("write_file", map[string]any{"path": "big", "content": "cut"}), edit("big", "the end", "THE END"),
		say("ok"))
	if _, stderr, err := output(agenth(m, "-no-sandbox", "-p", "x", "-C", dir)); err != nil {
		t.Fatal(stderr)
	}
	if got, _ := os.ReadFile(small); string(got) != "1 two two aaa" {
		t.Errorf("small = %q", got)
	}
	if info, _ := os.Stat(small); info.Mode().Perm() != 0o755 {
		t.Errorf("mode changed to %v", info.Mode())
	}
	if got, _ := os.ReadFile(big); string(got) != strings.Repeat("0123456789", 4000)+"THE END" {
		t.Errorf("big has %d bytes", len(got))
	}
	for _, want := range []string{"more than once", "not in the file", "cannot be empty", "path escapes", "too large to have been read whole"} {
		if !strings.Contains(m.last(), want) {
			t.Errorf("no %q in %s", want, m.last())
		}
	}
}

func TestStuckRunStops(t *testing.T) {
	t.Parallel()
	same := use("bash", map[string]any{"command": "echo same"})
	changing := use("bash", map[string]any{"command": "echo x >> log; wc -l < log"})
	m := newModel(t, changing, changing, changing, changing, same, same, same, say("never asked"))
	stdout, stderr, err := output(agenth(m, "-no-sandbox", "-p", "x", "-C", t.TempDir()))
	if err == nil || stdout != "" || !strings.Contains(stderr, "3 times in a row") || m.count() != 7 {
		t.Errorf("stdout %q, stderr %q, err %v, %d requests", stdout, stderr, err, m.count())
	}
}

func TestOldResultsAreTrimmed(t *testing.T) {
	t.Parallel()
	print := func(c string) string {
		return use("bash", map[string]any{"command": "printf '" + c + "%.0s' $(seq 9000)"})
	}
	m := newModel(t, print("A"), print("B"), print("C"), say("ok"))
	cmd := agenth(m, "-no-sandbox", "-p", "the task", "-C", t.TempDir())
	cmd.Env = append(cmd.Env, "AGENTH_CONTEXT_TOKENS=8000")
	if _, stderr, err := output(cmd); err != nil {
		t.Fatal(stderr)
	}
	run := func(c string) bool { return strings.Contains(m.last(), strings.Repeat(c, 9000)) }
	if run("A") || !run("C") || !strings.Contains(m.last(), "the task") {
		t.Errorf("A kept: %v, C kept: %v", run("A"), run("C"))
	}
	if n := strings.Count(m.last(), `"tool_call_id"`); n != 3 || !strings.Contains(m.last(), "old result removed") {
		t.Errorf("%d results in history, want 3 with a marker", n)
	}
	for _, bad := range []string{"AGENTH_CONTEXT_TOKENS=lots", "AGENTH_RUN_SECONDS=10m"} {
		cmd = agenth(m, "-p", "x")
		cmd.Env = append(cmd.Env, bad)
		if _, stderr, err := output(cmd); err == nil || !strings.Contains(stderr, "positive number") {
			t.Errorf("%s: %q, %v", bad, stderr, err)
		}
	}
}

func TestCommandsSeeOnlyListedVariables(t *testing.T) {
	t.Parallel()
	m := newModel(t, use("bash", map[string]any{"command": "env | sort"}), say("ok"))
	cmd := agenth(m, "-no-sandbox", "-p", "x", "-C", t.TempDir())
	cmd.Env = append(cmd.Env, "MY_TOKEN=hidden-value", "JAVA_HOME=/java", "OTHER=shown-value", "LC_ALL=C", "AGENTH_PASS_ENV=JAVA_HOME,OTHER,AGENTH_API_KEY")
	if _, stderr, err := output(cmd); err != nil {
		t.Fatal(stderr)
	}
	for _, want := range []string{"CI=true", "NO_COLOR=1", "PATH=", "LC_ALL=C", "JAVA_HOME=/java", "shown-value"} {
		if !strings.Contains(m.last(), want) {
			t.Errorf("no %q in %s", want, m.last())
		}
	}
	for _, secret := range []string{"hidden-value", "test-key"} {
		if strings.Contains(m.last(), secret) {
			t.Errorf("a command saw %q", secret)
		}
	}
}

func TestReminderAfterFailedCommand(t *testing.T) {
	t.Parallel()
	bash := func(script string) string { return use("bash", map[string]any{"command": script}) }
	for name, c := range map[string]struct {
		replies  []string
		requests int
		failed   bool
	}{
		"fixed before the end":  {[]string{bash("false"), bash("true"), say("ok")}, 3, false},
		"fixed after reminder":  {[]string{bash("false"), say("early"), bash("true"), say("ok")}, 4, false},
		"reminded only once":    {[]string{bash("false"), say("early"), bash("false"), say("ok")}, 4, true},
		"no command, no remark": {[]string{say("ok")}, 1, false},
	} {
		m := newModel(t, c.replies...)
		stdout, stderr, err := output(agenth(m, "-no-sandbox", "-p", "x", "-C", t.TempDir()))
		if (err != nil) != c.failed || strings.Contains(stderr, "last command failed") != c.failed || stdout != "ok\n" || m.count() != c.requests {
			t.Errorf("%s: stdout %q, stderr %q, %d requests, want %d", name, stdout, stderr, m.count(), c.requests)
		}
	}
}

func TestProjectInstructions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "AGENTS.md")
	_ = os.WriteFile(path, []byte("Always use tabs."), 0o600)
	m := newModel(t, say("ok"))
	if _, stderr, err := output(agenth(m, "-no-sandbox", "-p", "x", "-C", dir)); err != nil || !strings.Contains(m.last(), "Always use tabs.") {
		t.Errorf("stderr %q, request %s", stderr, m.last())
	}
	// A project must not be able to send the model a file from elsewhere.
	_ = os.Remove(path)
	_ = os.Symlink("/etc/passwd", path)
	if _, stderr, err := output(agenth(m, "-no-sandbox", "-p", "x", "-C", dir)); err == nil || !strings.Contains(stderr, "AGENTS.md") || m.count() != 1 {
		t.Errorf("stderr %q, err %v, %d requests", stderr, err, m.count())
	}
}

func TestPipesAreRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := newModel(t,
		use("read_file", map[string]any{"path": "pipe"}),
		use("write_file", map[string]any{"path": "pipe", "content": "x"}),
		use("edit_file", map[string]any{"path": "pipe", "old": "x", "new": "y"}),
		say("ok"))
	cmd := agenth(m, "-no-sandbox", "-p", "x", "-C", dir)
	hung := time.AfterFunc(20*time.Second, func() { _ = cmd.Process.Kill() })
	defer hung.Stop()
	_, stderr, err := output(cmd)
	if n := strings.Count(m.last(), "not a regular file"); err != nil || n != 3 {
		t.Errorf("%d of 3 tools refused the pipe, stderr %q, err %v", n, stderr, err)
	}
}

func TestRequireChange(t *testing.T) {
	t.Parallel()
	bash := func(script string) string { return use("bash", map[string]any{"command": script}) }
	for name, c := range map[string]struct {
		replies []string
		failed  bool
	}{
		"nothing done":          {[]string{say("early"), say("ok")}, true},
		"only .git changed":     {[]string{bash("touch .git/index; cat old"), say("early"), say("ok")}, true},
		"changed by bash":       {[]string{bash("echo new > old"), say("ok")}, false},
		"deleted by bash":       {[]string{bash("rm old"), say("ok")}, false},
		"changed when reminded": {[]string{say("early"), use("write_file", map[string]any{"path": "a/b", "content": "x"}), say("ok")}, false},
	} {
		dir := t.TempDir()
		_ = os.Mkdir(filepath.Join(dir, ".git"), 0o755)
		_ = os.WriteFile(filepath.Join(dir, "old"), []byte("old"), 0o600)
		m := newModel(t, c.replies...)
		stdout, stderr, err := output(agenth(m, "-no-sandbox", "-require-change", "-p", "x", "-C", dir))
		if (err != nil) != c.failed || strings.Contains(stderr, "no file was changed") != c.failed || stdout != "ok\n" || m.count() != len(c.replies) {
			t.Errorf("%s: stdout %q, stderr %q, err %v, %d requests", name, stdout, stderr, err, m.count())
		}
	}
}

func TestRepeatedFailuresStop(t *testing.T) {
	t.Parallel()
	a, b := use("bash", map[string]any{"command": "echo a; false"}), use("nope", nil)
	edit := use("write_file", map[string]any{"path": "f", "content": "x"})
	run := func(replies ...string) (*fakeModel, string, error) {
		m := newModel(t, replies...)
		_, stderr, err := output(agenth(m, "-no-sandbox", "-p", "x", "-C", t.TempDir()))
		return m, stderr, err
	}
	m, stderr, err := run(a, b, a, b, a, b, a, b, a, b, say("never asked"))
	if err == nil || !strings.Contains(stderr, "failed for 10 turns") || m.count() != 10 || strings.Count(m.last(), "try a different approach") != 1 {
		t.Errorf("alternating failures: stderr %q, err %v, %d requests", stderr, err, m.count())
	}
	// Failing tests with edits between them are normal work.
	m, stderr, err = run(a, edit, a, edit, a, edit, a, edit, a, edit, a, edit, a, edit, a, edit, a, edit, a, edit, a, edit,
		use("bash", map[string]any{"command": "true"}), say("ok"))
	if err != nil || strings.Contains(m.last(), "try a different approach") {
		t.Errorf("test and fix: stderr %q, err %v", stderr, err)
	}
}
