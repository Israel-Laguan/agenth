package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The test binary doubles as agenth itself and as an MCP server.
func TestMain(m *testing.M) {
	switch os.Getenv("AGENTH_TEST_AS") {
	case "agenth":
		_ = os.Setenv("AGENTH_TEST_AS", "")
		main()
		os.Exit(0)
	case "mcp":
		_ = echoServer().Run(context.Background(), &mcp.StdioTransport{})
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func echoServer() *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "echo", Version: "1"}, nil)
	type in struct {
		Text string `json:"text"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "echo.it", Description: "echo"},
		func(_ context.Context, _ *mcp.CallToolRequest, args in) (*mcp.CallToolResult, any, error) {
			text := "echo:" + args.Text + " key:" + os.Getenv("AGENTH_API_KEY")
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
		})
	return server
}

// fakeModel answers each request with the next scripted reply and records requests.
type fakeModel struct {
	*httptest.Server
	mu       sync.Mutex
	replies  []string
	requests []string
}

func newModel(t *testing.T, replies ...string) *fakeModel {
	m := &fakeModel{replies: replies}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		_, _ = body.ReadFrom(r.Body)
		m.mu.Lock()
		defer m.mu.Unlock()
		m.requests = append(m.requests, body.String())
		if r.Header.Get("Authorization") != "Bearer test-key" || len(m.replies) == 0 {
			http.Error(w, "no reply scripted", http.StatusBadRequest)
			return
		}
		reply := m.replies[0]
		m.replies = m.replies[1:]
		if reply == "503" {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":%s}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`, reply)
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *fakeModel) last() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.requests[len(m.requests)-1]
}

func (m *fakeModel) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.requests)
}

func say(text string) string { return fmt.Sprintf(`{"content":%q}`, text) }

func use(tool string, args map[string]any) string {
	raw, _ := json.Marshal(args)
	return fmt.Sprintf(`{"content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":%q,"arguments":%q}}]}`, tool, raw)
}

func agenth(m *fakeModel, args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "AGENTH_TEST_AS=agenth", "AGENTH_MODEL=fake", "AGENTH_API_KEY=test-key", "AGENTH_BASE_URL="+m.URL)
	return cmd
}

func output(cmd *exec.Cmd) (stdout, stderr string, err error) {
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err = cmd.Run()
	return o.String(), e.String(), err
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
	if want := "agenth: working (model fake)\nagenth: model API: 503 Service Unavailable: busy; trying again in 1s\nagenth: done (6 turns, 30 tokens)\n"; stderr != want {
		t.Errorf("stderr %q, want %q", stderr, want)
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
	if stdout, _, err := output(agenth(m, "-h")); err != nil || stdout != usage {
		t.Errorf("-h printed %q, err %v", stdout, err)
	}
	if stdout, _, err := output(agenth(m, "-version")); err != nil || stdout != "agenth dev\n" {
		t.Errorf("-version printed %q, err %v", stdout, err)
	}
}

// parent is the ACP client side.
type parent struct {
	acp.Client // panics on anything the agent should not call
	mu         sync.Mutex
	answer     acp.PermissionOptionId
	asked      []string
	text       string
	updates    []string // thoughts and tool states, in order
	started    chan struct{}
}

func (p *parent) RequestPermission(_ context.Context, r acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	raw, _ := json.Marshal(r.ToolCall.RawInput)
	title, _ := r.ToolCall.Title.Value()
	p.asked = append(p.asked, title+" "+string(raw))
	return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected(p.answer)}, nil
}

func (p *parent) SessionUpdate(_ context.Context, n acp.SessionNotification) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c := n.Update.AgentMessageChunk; c != nil {
		p.text += c.Content.Text.Text
	}
	if c := n.Update.AgentThoughtChunk; c != nil {
		p.updates = append(p.updates, c.Content.Text.Text)
	}
	if c := n.Update.ToolCallUpdate; c != nil {
		if status, ok := c.Status.Value(); ok {
			p.updates = append(p.updates, string(status))
		}
	}
	if n.Update.ToolCall != nil {
		p.started <- struct{}{}
	}
	return nil
}

func startACP(t *testing.T, m *fakeModel, p *parent) (*acp.ClientSideConnection, func()) {
	p.started = make(chan struct{}, 10)
	cmd := agenth(m)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	conn := acp.NewClientSideConnection(p, in, out)
	return conn, func() {
		_ = in.Close()
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("agenth exit: %v", err)
			}
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			t.Error("agenth did not exit when the parent disconnected")
		}
	}
}

func TestACPSession(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dir := t.TempDir()
	m := newModel(t,
		use("bash", map[string]any{"command": "touch denied"}), say("first"),
		use("echo__echo_it", map[string]any{"text": "hi"}), say("second"))
	p := &parent{answer: "reject"}
	conn, stop := startACP(t, m, p)
	defer stop()
	if _, err := conn.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}); err != nil {
		t.Fatal(err)
	}
	server := acp.McpServer{Stdio: &acp.McpServerStdio{Name: "echo", Command: os.Args[0], Args: []string{},
		Env: []acp.EnvVariable{{Name: "AGENTH_TEST_AS", Value: "mcp"}}}}
	s, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{server}})
	if err != nil {
		t.Fatal(err)
	}
	prompt := func(text string) {
		t.Helper()
		r, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock(text)}})
		if err != nil || r.StopReason != acp.StopReasonEndTurn {
			t.Fatalf("prompt: %v, %v", r.StopReason, err)
		}
		if u := r.Usage; u == nil || u.InputTokens != 6 || u.OutputTokens != 4 || u.TotalTokens != 10 {
			t.Errorf("usage of this prompt's two turns: %+v", u)
		}
	}
	prompt("order one")
	if _, err := os.Stat(filepath.Join(dir, "denied")); err == nil {
		t.Error("a rejected command ran")
	}
	if !strings.Contains(m.last(), "permission denied") {
		t.Errorf("model was not told: %s", m.last())
	}
	p.mu.Lock()
	p.answer = "once"
	p.mu.Unlock()
	prompt("order two")
	for _, want := range []string{"order one", "order two", "echo:hi"} {
		if !strings.Contains(m.last(), want) {
			t.Errorf("history lacks %q: %s", want, m.last())
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if strings.Contains(m.last(), "Nobody can answer") {
		t.Error("the model was told that nobody can answer, but the parent may")
	}
	if len(p.asked) != 2 || !strings.Contains(p.asked[0], "touch denied") || !strings.HasPrefix(p.asked[1], "echo__echo.it ") || p.text != "firstsecond" {
		t.Errorf("asked %q, text %q", p.asked, p.text)
	}
	if _, err := conn.CloseSession(ctx, acp.CloseSessionRequest{SessionId: s.SessionId}); err != nil {
		t.Error(err)
	}
}

// A cancel and a disconnect must both kill the running command, children included.
func TestACPStopsRunningCommand(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"cancel", "disconnect"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			dir := t.TempDir()
			m := newModel(t, use("bash", map[string]any{"command": "(touch began; sleep 2; touch survived) & wait"}))
			p := &parent{answer: "always"}
			conn, stop := startACP(t, m, p)
			s, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
			if err != nil {
				t.Fatal(err)
			}
			result := make(chan acp.StopReason, 1)
			go func() {
				r, _ := conn.Prompt(ctx, acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
				result <- r.StopReason
			}()
			for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if _, err := os.Stat(filepath.Join(dir, "began")); err == nil {
					break
				} else if time.Now().After(deadline) {
					t.Fatal("command never started")
				}
			}
			if how == "cancel" {
				_ = conn.Cancel(ctx, acp.CancelNotification{SessionId: s.SessionId})
				if r := <-result; r != acp.StopReasonCancelled {
					t.Errorf("stop reason %q", r)
				}
			}
			stop()
			time.Sleep(2500 * time.Millisecond)
			if _, err := os.Stat(filepath.Join(dir, "survived")); err == nil {
				t.Error("the command outlived the stop")
			}
		})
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

func TestACPSessionGoesOnAfterStuck(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	same := use("bash", map[string]any{"command": "echo same"})
	m := newModel(t, same, same, same, say("fine"))
	p := &parent{answer: "always"}
	conn, stop := startACP(t, m, p)
	defer stop()
	s, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []acp.StopReason{acp.StopReasonMaxTurnRequests, acp.StopReasonEndTurn} {
		r, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
		if err != nil || r.StopReason != want {
			t.Fatalf("stop %q, err %v; want %q", r.StopReason, err, want)
		}
	}
	if n := strings.Count(m.last(), `"tool_call_id"`); n != 3 {
		t.Errorf("%d tool results in history, want 3", n)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !strings.Contains(p.text, "3 times in a row") {
		t.Errorf("the parent was not told why: %q", p.text)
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
	cmd = agenth(m, "-p", "x")
	cmd.Env = append(cmd.Env, "AGENTH_CONTEXT_TOKENS=lots")
	if _, stderr, err := output(cmd); err == nil || !strings.Contains(stderr, "positive number") {
		t.Errorf("bad limit: %q, %v", stderr, err)
	}
}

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

func TestEmptyAnswers(t *testing.T) {
	t.Parallel()
	empty := `{"content":" ","reasoning_content":""}`
	for name, c := range map[string]struct {
		replies []string
		stdout  string
		failed  bool
	}{
		"answer in reasoning_content": {[]string{`{"content":"","reasoning_content":"42"}`}, "42\n", false},
		"content comes first":         {[]string{`{"content":"42","reasoning_content":"hmm"}`}, "42\n", false},
		"answers when asked again":    {[]string{empty, say("42")}, "42\n", false},
		"empty twice":                 {[]string{empty, empty}, "", true},
	} {
		m := newModel(t, c.replies...)
		stdout, stderr, err := output(agenth(m, "-no-sandbox", "-p", "x", "-C", t.TempDir()))
		if (err != nil) != c.failed || strings.Contains(stderr, "empty answer") != c.failed || stdout != c.stdout || m.count() != len(c.replies) {
			t.Errorf("%s: stdout %q, stderr %q, err %v, %d requests", name, stdout, stderr, err, m.count())
		}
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

func writeProfiles(t *testing.T, home, config string) {
	t.Helper()
	_ = os.MkdirAll(filepath.Join(home, ".agenth"), 0o700)
	if err := os.WriteFile(filepath.Join(home, ".agenth", "config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestProfiles(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	m := newModel(t, say("ok"), say("ok"))
	run := func(args ...string) (string, error) {
		cmd := agenth(m, append(args, "-no-sandbox", "-p", "x", "-C", t.TempDir())...)
		// The profile's key must not go to a URL from the environment, nor the reverse.
		cmd.Env = append(cmd.Env, "HOME="+home, "AGENTH_BASE_URL=http://127.0.0.1:1", "AGENTH_API_KEY=env-key", "AGENTH_MODEL=env-model", "AGENTH_CONTEXT_TOKENS=bad")
		_, stderr, err := output(cmd)
		return stderr, err
	}
	if stderr, err := run("-profile", "strong"); err == nil || !strings.Contains(stderr, "config.json: no such file") {
		t.Errorf("no file: stderr %q, err %v", stderr, err)
	}
	writeProfiles(t, home, fmt.Sprintf(`{"profiles": {
		"strong": {"base_url": %q, "model": "big", "api_key": "test-key", "context_tokens": 5000},
		"no-model": {"base_url": %q, "api_key": "test-key"},
		"no-url": {"model": "big", "api_key": "test-key"},
		"negative": {"model": "big", "context_tokens": -1}}}`, m.URL, m.URL))
	for _, c := range []struct{ profile, override, model string }{{"strong", "", "big"}, {"no-model", "other", "other"}} {
		stderr, err := run("-profile", c.profile, "-model", c.override)
		if err != nil || !strings.Contains(m.last(), `"model":"`+c.model+`"`) {
			t.Errorf("%v: stderr %q, err %v", c, stderr, err)
		}
	}
	for profile, want := range map[string]string{"no-model": "no model", "no-url": "no base_url", "negative": "positive number", "nope": "only: negative, no-model, no-url, strong", "": "has no profile"} {
		if stderr, err := run("-profile", profile); err == nil || !strings.Contains(stderr, want) {
			t.Errorf("profile %q: stderr %q, err %v; want %q", profile, stderr, err, want)
		}
	}
	writeProfiles(t, home, `{"profiles": {"strong": {"baseurl": "http://x", "model": "big", "api_key": "secret-key"}}}`)
	if stderr, err := run("-profile", "strong"); err == nil || !strings.Contains(stderr, "baseurl") || strings.Contains(stderr, "secret-key") {
		t.Errorf("misspelled field: stderr %q, err %v", stderr, err)
	}
	if m.count() != 2 {
		t.Errorf("%d requests, want 2", m.count())
	}
}

func TestModelSettings(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	m := newModel(t)
	run := func(profile, model string) (string, error) {
		m.mu.Lock()
		m.replies = []string{say("ok")}
		m.mu.Unlock()
		cmd := agenth(m, "-profile", profile, "-model", model, "-no-sandbox", "-p", "x", "-C", t.TempDir())
		cmd.Env = append(cmd.Env, "HOME="+home)
		_, stderr, err := output(cmd)
		return stderr, err
	}
	bad := ""
	for _, f := range []string{"model", "messages", "tools", "stream", "n"} {
		bad += fmt.Sprintf(`, "bad-%s": {"model": "m", "models": {"other": {"params": {%q: 1}}}}`, f, f)
	}
	writeProfiles(t, home, fmt.Sprintf(`{"profiles": {"p": {
		"base_url": %q, "api_key": "test-key", "model": "org/big:free",
		"params": {"max_tokens": 900, "top_p": 0.5},
		"models": {
			"listed": {"params": {"reasoning": {"effort": "low"}}},
			"quick": {"model": "org/big:free", "params": {"reasoning": {"enabled": false}}},
			"plain": {"params": {}},
			"size-only": {"context_tokens": 5000}}},
		"bad-size": {"model": "m", "models": {"other": {"context_tokens": -1}}}%s}}`, m.URL, bad))
	const own = `"max_tokens":900`
	for _, c := range []struct {
		name, model, params string
		note                bool
	}{
		{"", "org/big:free", own, false},
		{"listed", "listed", `"reasoning":{"effort":"low"}`, false},
		{"quick", "org/big:free", `"reasoning":{"enabled":false}`, false},
		{"plain", "plain", "", false},
		{"size-only", "size-only", own, false},
		{"unlisted", "unlisted", own, true},
	} {
		stderr, err := run("p", c.name)
		if err != nil {
			t.Fatalf("%q: %v, stderr %q", c.name, err, stderr)
		}
		req := m.last()
		if !strings.Contains(req, `"model":"`+c.model+`"`) || !strings.Contains(req, c.params) || !strings.Contains(stderr, c.params) {
			t.Errorf("%q: stderr %q, request %s", c.name, stderr, req)
		}
		if strings.Contains(req, own) != (c.params == own) { // replaced, not merged
			t.Errorf("%q: wrong use of the profile's params: %s", c.name, req)
		}
		if strings.Contains(stderr, "does not list") != c.note {
			t.Errorf("%q: stderr %q, want a note: %v", c.name, stderr, c.note)
		}
	}
	sent := m.count()
	for _, f := range []string{"model", "messages", "tools", "stream", "n"} {
		if stderr, err := run("bad-"+f, ""); err == nil || !strings.Contains(stderr, `params cannot set "`+f+`"`) {
			t.Errorf("%s in params: stderr %q, err %v", f, stderr, err)
		}
	}
	if stderr, err := run("bad-size", ""); err == nil || !strings.Contains(stderr, "positive number") {
		t.Errorf("bad size: stderr %q, err %v", stderr, err)
	}
	writeProfiles(t, home, `{"profiles": {"p": {"model": "m", "models": {"m": {"parms": {}}}}}}`)
	if stderr, err := run("p", ""); err == nil || !strings.Contains(stderr, "parms") {
		t.Errorf("misspelled field: stderr %q, err %v", stderr, err)
	}
	if m.count() != sent {
		t.Error("a request was sent with a bad config")
	}
}

// A cut call can be valid JSON with half a file in it.
func TestCutToolCallsDoNotRun(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	write := use("write_file", map[string]any{"path": "a.txt", "content": "half"})
	for name, c := range map[string]struct {
		reply, params string
		runs          bool
	}{
		"finish reason":   {write + `,"finish_reason":"length"`, `{}`, false},
		"context is full": {write + `,"finish_reason":"model_length"`, `{}`, false},
		"native reason":   {write + `,"finish_reason":"tool_calls","native_finish_reason":"length"`, `{}`, false},
		"limit reached":   {write + `,"finish_reason":"tool_calls"`, `{"max_tokens": 2}`, false}, // the fake model reports 2
		"new limit name":  {write, `{"max_completion_tokens": 2}`, false},
		"below the limit": {write + `,"finish_reason":"tool_calls"`, `{"max_tokens": 3}`, true},
		"no limit":        {write, `{"max_tokens": null}`, true},
	} {
		m := newModel(t, c.reply, say("ok"))
		writeProfiles(t, home, fmt.Sprintf(`{"profiles": {"p": {"base_url": %q, "api_key": "test-key", "model": "m", "params": %s}}}`, m.URL, c.params))
		dir := t.TempDir()
		cmd := agenth(m, "-profile", "p", "-no-sandbox", "-p", "x", "-C", dir)
		cmd.Env = append(cmd.Env, "HOME="+home)
		if _, stderr, err := output(cmd); err != nil {
			t.Fatalf("%s: %v, stderr %q", name, err, stderr)
		}
		_, err := os.Stat(filepath.Join(dir, "a.txt"))
		if (err == nil) != c.runs || strings.Contains(m.last(), "reply was cut") == c.runs {
			t.Errorf("%s: file: %v, request %s", name, err, m.last())
		}
	}
}

// An API that rejects an empty assistant message would reject the whole session.
func TestEmptyReplyIsNotSentBack(t *testing.T) {
	t.Parallel()
	for name, reply := range map[string]string{
		"empty":         `{"content":""}`,
		"no content":    `{"content":null}`,
		"only thinking": `{"content":[{"type":"thinking","thinking":[{"type":"text","text":"hmm"}]}]}`,
	} {
		m := newModel(t, reply, say("42"))
		if stdout, stderr, err := output(agenth(m, "-no-sandbox", "-p", "x", "-C", t.TempDir())); err != nil || stdout != "42\n" {
			t.Fatalf("%s: stdout %q, stderr %q, err %v", name, stdout, stderr, err)
		}
		if !strings.Contains(m.last(), `{"role":"assistant","content":"(empty reply)"}`) {
			t.Errorf("%s: request %s", name, m.last())
		}
	}
}

// Mistral sends its thinking as parts of the content, and wants them back.
func TestContentAsList(t *testing.T) {
	t.Parallel()
	parts := `[{"type":"thinking","thinking":[{"type":"text","text":"hmm"}]},{"type":"text","text":"4"},{"type":"text","text":"2"}]`
	call := use("bash", map[string]any{"command": "true"})
	m := newModel(t,
		strings.Replace(call, `"content":null`, `"content":`+parts, 1),
		`{"content":`+parts+`}`,
		say("bye"))
	p := &parent{answer: "once"}
	conn, stop := startACP(t, m, p)
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if r, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("go")}}); err != nil || r.StopReason != acp.StopReasonEndTurn {
			t.Fatalf("stop %q, err %v", r.StopReason, err)
		}
	}
	if n := strings.Count(m.last(), `"content":`+parts); n != 2 {
		t.Errorf("%d lists sent back, want 2: %s", n, m.last())
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.text != "42\n\n42bye" {
		t.Errorf("text %q", p.text)
	}
}

func TestACPCutAndFilteredReplies(t *testing.T) {
	t.Parallel()
	write := use("write_file", map[string]any{"path": "a.txt", "content": "half"})
	for name, c := range map[string]struct {
		reply    string
		stop     acp.StopReason
		inMemory bool // the next request still has the first prompt
	}{
		"context is full": {say("half") + `,"finish_reason":"model_length"`, acp.StopReasonMaxTokens, true},
		"filtered text":   {say("half") + `,"finish_reason":"content_filter"`, acp.StopReasonRefusal, false},
		"filtered call":   {write + `,"finish_reason":"content_filter"`, acp.StopReasonRefusal, false},
	} {
		m := newModel(t, c.reply, say("fine"))
		conn, stop := startACP(t, m, &parent{answer: "always"})
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		dir := t.TempDir()
		s, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
		if err != nil {
			t.Fatal(err)
		}
		if r, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("first prompt")}}); err != nil || r.StopReason != c.stop {
			t.Errorf("%s: stop %q, err %v; want %q", name, r.StopReason, err, c.stop)
		}
		if r, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("second")}}); err != nil || r.StopReason != acp.StopReasonEndTurn {
			t.Errorf("%s: second prompt: stop %q, err %v", name, r.StopReason, err)
		}
		if strings.Contains(m.last(), "first prompt") != c.inMemory {
			t.Errorf("%s: request %s", name, m.last())
		}
		if _, err := os.Stat(filepath.Join(dir, "a.txt")); err == nil {
			t.Errorf("%s: the filtered call ran", name)
		}
		cancel()
		stop()
	}
}

func TestThinkingIsSentBack(t *testing.T) {
	t.Parallel()
	call := `"tool_calls":[{"id":"c1","type":"function","extra_content":{"google":{"thought_signature":"sig"}},"function":{"name":"bash","arguments":"{\"command\":\"true\"}"}}]`
	m := newModel(t,
		`{"content":null,"reasoning":"why","reasoning_content":"","reasoning_details":[{"type":"x","data":"abc"}],`+call+`}`,
		`{"content":"","reasoning":"the answer","reasoning_details":null}`)
	stdout, stderr, err := output(agenth(m, "-no-sandbox", "-p", "x", "-C", t.TempDir()))
	if err != nil || stdout != "the answer\n" {
		t.Fatalf("stdout %q, stderr %q, err %v", stdout, stderr, err)
	}
	for _, want := range []string{`"reasoning":"why"`, `"reasoning_content":""`, `"reasoning_details":[{"type":"x","data":"abc"}]`, `"extra_content":{"google":{"thought_signature":"sig"}}`} {
		if !strings.Contains(m.last(), want) {
			t.Errorf("request lacks %s: %s", want, m.last())
		}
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

// A second prompt waits for the first. A cancel stops both, but not a later one.
func TestACPPromptsWaitTheirTurn(t *testing.T) {
	t.Parallel()
	for _, cancelled := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		dir := t.TempDir()
		m := newModel(t, use("bash", map[string]any{"command": "sleep 1; echo x > first"}), say("one"), say("two"), say("three"))
		p := &parent{answer: "once"}
		conn, stop := startACP(t, m, p)
		s, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
		if err != nil {
			t.Fatal(err)
		}
		results := make(chan acp.StopReason, 2)
		prompt := func() {
			r, _ := conn.Prompt(ctx, acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
			results <- r.StopReason
		}
		go prompt()
		<-p.started
		go prompt()
		want := acp.StopReasonEndTurn
		if cancelled {
			want = acp.StopReasonCancelled
			time.Sleep(300 * time.Millisecond) // the second prompt has to be there
			_ = conn.Cancel(ctx, acp.CancelNotification{SessionId: s.SessionId})
		}
		if a, b := <-results, <-results; a != want || b != want {
			t.Errorf("cancelled %v: stop reasons %q and %q", cancelled, a, b)
		}
		if _, err := os.Stat(filepath.Join(dir, "first")); (err == nil) == cancelled {
			t.Errorf("cancelled %v: file: %v", cancelled, err)
		}
		if prompt(); <-results != acp.StopReasonEndTurn {
			t.Errorf("cancelled %v: the next prompt did not run", cancelled)
		}
		cancel()
		stop()
	}
}

func TestACPSaysTheWorkIsNotVerified(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	m := newModel(t, use("bash", map[string]any{"command": "false"}), say("All good."), say("All good!"))
	p := &parent{answer: "once"}
	conn, stop := startACP(t, m, p)
	defer stop()
	s, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
	var reason string
	_ = r.Meta.Get("agenth/unverified", &reason)
	p.mu.Lock()
	defer p.mu.Unlock()
	if want := "All good.\n\nAll good!\n\nthe last command failed, so the work is not verified"; err != nil || r.StopReason != acp.StopReasonEndTurn || reason != "the last command failed, so the work is not verified" || p.text != want {
		t.Errorf("stop %q, err %v, text %q", r.StopReason, err, p.text)
	}
}
