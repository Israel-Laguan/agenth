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
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":%s}],"usage":{"total_tokens":5}}`, reply)
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *fakeModel) last() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.requests[len(m.requests)-1]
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
		say("all done"))
	stdout, stderr, err := output(agenth(m, "-p", "do it", "-C", dir))
	if err != nil || stdout != "all done\n" {
		t.Fatalf("stdout %q, stderr %q, err %v", stdout, stderr, err)
	}
	if want := "agenth: working (model fake)\nagenth: done (4 turns, 20 tokens)\n"; stderr != want {
		t.Errorf("stderr %q, want %q", stderr, want)
	}
	for _, want := range []string{"wrote 5 bytes", "path escapes", "hello key:.", "exit status 3"} {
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
	stdout, stderr, err := output(agenth(m, "-f", task, "-mcp", cfg, "-C", dir))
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
		"no reply scripted":       {"-p", "x"},
		"no such file":            {"-f", "/does/not/exist"},
		"unexpected argument":     {"hello"},
		"-C needs -p or -f: over": {"-C", "/"},
	} {
		stdout, stderr, err := output(agenth(m, args...))
		if err == nil || stdout != "" || !strings.Contains(stderr, want) {
			t.Errorf("%v: stdout %q, stderr %q, err %v; want %q", args, stdout, stderr, err, want)
		}
	}
	if stdout, _, err := output(agenth(m, "-h")); err != nil || stdout != usage {
		t.Errorf("-h printed %q, err %v", stdout, err)
	}
}

// parent is the ACP client side.
type parent struct {
	acp.Client // panics on anything the agent should not call
	mu         sync.Mutex
	answer     acp.PermissionOptionId
	asked      []string
	text       string
	started    chan struct{}
}

func (p *parent) RequestPermission(_ context.Context, r acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	raw, _ := json.Marshal(r.ToolCall.RawInput)
	p.asked = append(p.asked, *r.ToolCall.Title+" "+string(raw))
	return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected(p.answer)}, nil
}

func (p *parent) SessionUpdate(_ context.Context, n acp.SessionNotification) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c := n.Update.AgentMessageChunk; c != nil {
		p.text += c.Content.Text.Text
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
	if len(p.asked) != 2 || !strings.Contains(p.asked[0], "touch denied") || p.text != "firstsecond" {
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
