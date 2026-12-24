package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPServerThatCannotBeHeldIsRefused(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("needs bash")
	}
	s, dir := newSet(t)
	t.Setenv("PATH", t.TempDir())
	cmd := exec.Command(bash, "-c", "read -r _")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if _, err := (&heldTransport{CommandTransport: mcp.CommandTransport{Command: cmd}}).Connect(context.Background()); err == nil || cmd.ProcessState == nil {
		t.Errorf("err %v, server %v", err, cmd.ProcessState)
	}
	err = s.addMCP(context.Background(), dir, "", acp.McpServer{Stdio: &acp.McpServerStdio{Name: "m", Command: bash, Args: []string{"-c", "read -r _"}}})
	if err == nil || !strings.Contains(err.Error(), "keep track") {
		t.Errorf("err %v", err)
	}
}

// The SDK waits for a server that fails to start, before agenth stops its group.
func TestMCPServerKeepsItsNumberFromTheStart(t *testing.T) {
	needsProc(t)
	cmd := exec.Command("bash", "-c", "exit 1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	held := &heldTransport{CommandTransport: mcp.CommandTransport{Command: cmd}}
	conn, err := held.Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if cmd.ProcessState == nil || syscall.Kill(-cmd.Process.Pid, 0) != nil {
		t.Errorf("waited for: %v, and the number is free", cmd.ProcessState)
	}
	held.end()
	if syscall.Kill(-cmd.Process.Pid, 0) == nil {
		t.Error("the number is still held after the end")
	}

	s, dir := newSet(t)
	server := &acp.McpServerStdio{Name: "m", Command: "bash", Args: []string{"-c", "sleep 60 >/dev/null 2>&1 & echo $! > pid; exit 1"}}
	if err := s.addMCP(context.Background(), dir, "", acp.McpServer{Stdio: server}); err == nil {
		t.Error("connected")
	}
	pid, err := os.ReadFile(filepath.Join(dir, "pid"))
	for i := 0; alive(strings.TrimSpace(string(pid))) && i < 100; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || alive(strings.TrimSpace(string(pid))) {
		t.Errorf("the child of the server is alive, %v", err)
	}
}

func TestHangingMCPServerEndsWithItsChildren(t *testing.T) {
	needsProc(t)
	s, dir := newSet(t)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(500*time.Millisecond, cancel)
	server := &acp.McpServerStdio{Name: "m", Command: "bash", Args: []string{"-c", "sleep 60 & echo $! > pid; wait"}}
	if err := s.addMCP(ctx, dir, "", acp.McpServer{Stdio: server}); err == nil {
		t.Fatal("connected")
	}
	pid, err := os.ReadFile(filepath.Join(dir, "pid"))
	for i := 0; alive(strings.TrimSpace(string(pid))) && i < 100; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || alive(strings.TrimSpace(string(pid))) {
		t.Errorf("the child of the server is alive, %v", err)
	}
}

// The call a server ends in says so and is not repeated. The next one works, also
// after a server that ended between two calls.
func TestMCPServerIsStartedAgain(t *testing.T) {
	s, dir := newSet(t)
	script := `echo start >> starts
while read -r line; do
	id=$(sed -n 's/.*"id":\([0-9]*\).*/\1/p' <<< "$line")
	case $line in
	*'"initialize"'*) r='{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"m","version":"1"}}' ;;
	*'"tools/list"'*) r='{"tools":[{"name":"t","inputSchema":{"type":"object"}}]}' ;;
	*die*) echo call >> calls; exit 1 ;;
	*later*) echo "{\"jsonrpc\":\"2.0\",\"id\":$id,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"bye\"}]}}"; exit 0 ;;
	*'"tools/call"'*) r='{"content":[{"type":"text","text":"hi"}]}' ;;
	*) continue ;;
	esac
	echo "{\"jsonrpc\":\"2.0\",\"id\":$id,\"result\":$r}"
done`
	if err := s.addMCP(context.Background(), dir, "", acp.McpServer{Stdio: &acp.McpServerStdio{Name: "m", Command: "bash", Args: []string{"-c", script}}}); err != nil {
		t.Fatal(err)
	}
	run := s.List[len(s.List)-1].Run
	for i, c := range []struct{ args, out string }{{`{"a":1}`, "hi\n"}, {`{"a":"die"}`, ""}, {`{"a":1}`, "hi\n"}, {`{"a":"later"}`, "bye\n"}, {`{"a":1}`, "hi\n"}} {
		time.Sleep(100 * time.Millisecond) // for the end after "later" to be seen
		if out, err := run(context.Background(), json.RawMessage(c.args)); out != c.out || (err == nil) != (c.out != "") {
			t.Errorf("call %d: %q, %v", i, out, err)
		}
	}
	starts, _ := os.ReadFile(filepath.Join(dir, "starts"))
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if string(starts) != "start\nstart\nstart\n" || string(calls) != "call\n" {
		t.Errorf("started %q, deadly calls %q", starts, calls)
	}
}

// An HTTP server that has lost the session may have begun the call.
func TestCallIsNotRepeatedAfterALostSession(t *testing.T) {
	calls := 0
	server := mcp.NewServer(&mcp.Implementation{Name: "m", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "t"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "hi"}}}, nil, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), `"tools/call"`) {
			if calls++; calls == 1 {
				http.Error(w, "session not found", http.StatusNotFound)
				return
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(web.Close) // after the session's own cleanup, as it waits for open streams
	s, dir := newSet(t)
	if err := s.addMCP(context.Background(), dir, "", acp.McpServer{Http: &acp.McpServerHttpInline{Name: "m", Url: web.URL}}); err != nil {
		t.Fatal(err)
	}
	run := s.List[len(s.List)-1].Run
	if out, err := run(context.Background(), json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "not repeated") || calls != 1 {
		t.Errorf("lost session: %q, %v, %d calls", out, err, calls)
	}
	if out, err := run(context.Background(), json.RawMessage(`{}`)); err != nil || out != "hi\n" || calls != 2 {
		t.Errorf("after it: %q, %v, %d calls", out, err, calls)
	}
}

// The headers can hold a key, which is not for another site.
func TestMCPHeadersDoNotFollowARedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("another site got %s with Authorization %q", r.Method, r.Header.Get("Authorization"))
	}))
	defer other.Close()
	web := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer web.Close()
	s, dir := newSet(t)
	server := &acp.McpServerHttpInline{Name: "m", Url: web.URL, Headers: []acp.HttpHeader{{Name: "Authorization", Value: "key"}}}
	if err := s.addMCP(context.Background(), dir, "", acp.McpServer{Http: server}); err == nil {
		t.Error("the redirect was followed")
	}
}

// The SDK gives up after 5 s.
func TestCloseDoesNotWaitForAHangingServer(t *testing.T) {
	t.Parallel()
	server := mcp.NewServer(&mcp.Implementation{Name: "m", Version: "1"}, nil)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	dropped, release := make(chan struct{}), make(chan struct{})
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			select {
			case <-r.Context().Done():
				close(dropped)
			case <-release:
			}
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer web.Close()
	defer close(release)
	s, dir := newSet(t)
	if err := s.addMCP(context.Background(), dir, "", acp.McpServer{Http: &acp.McpServerHttpInline{Name: "m", Url: web.URL}}); err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	select {
	case err := <-closed:
		if err == nil {
			t.Error("the hanging server is not reported")
		}
	case <-time.After(15 * time.Second):
		t.Error("Close waits for the server")
	}
	select {
	case <-dropped:
	case <-time.After(2 * time.Second):
		t.Error("the request goes on after Close")
	}
}

// A server's own environment cannot take the session's mark away.
func TestMCPServerKeepsTheMark(t *testing.T) {
	s, dir := newSet(t)
	env := []acp.EnvVariable{{Name: "AGENTH_SESSION", Value: "other"}}
	server := &acp.McpServerStdio{Name: "m", Command: "bash", Args: []string{"-c", "echo $AGENTH_SESSION > mark"}, Env: env}
	_ = s.addMCP(context.Background(), dir, "AGENTH_SESSION=mine", acp.McpServer{Stdio: server})
	if got, err := os.ReadFile(filepath.Join(dir, "mark")); string(got) != "mine\n" {
		t.Errorf("mark %q, %v", got, err)
	}
}

func TestMCPCallTimesOut(t *testing.T) {
	defer func(d time.Duration) { mcpCallTimeout = d }(mcpCallTimeout)
	mcpCallTimeout = 100 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	server := mcp.NewServer(&mcp.Implementation{Name: "slow", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "hang"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		<-ctx.Done() // ignores its own cancellation, as a stuck server would
		return nil, nil, ctx.Err()
	})
	here, there := mcp.NewInMemoryTransports()
	if _, err := server.Connect(ctx, there, nil); err != nil {
		t.Fatal(err)
	}
	conn, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, here, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callMCP(ctx, conn, "hang", []byte("{}")); err == nil || !strings.Contains(err.Error(), "no answer after 100ms") {
		t.Errorf("err %v", err)
	}
}
