package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The call a server ends in says so and is not repeated. The next one works, also
// after a server that ended between two calls.
func TestMCPServerIsStartedAgain(t *testing.T) {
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
	s, dir, err := newSet(t, acp.McpServer{Stdio: &acp.McpServerStdio{Name: "m", Command: "bash", Args: []string{"-c", script}}})
	if err != nil {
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
	s, _, err := newSet(t, acp.McpServer{Http: &acp.McpServerHttpInline{Name: "m", Url: web.URL}})
	if err != nil {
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
	server := &acp.McpServerHttpInline{Name: "m", Url: web.URL, Headers: []acp.HttpHeader{{Name: "Authorization", Value: "key"}}}
	if _, _, err := newSet(t, acp.McpServer{Http: server}); err == nil {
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
	s, _, err := newSet(t, acp.McpServer{Http: &acp.McpServerHttpInline{Name: "m", Url: web.URL}})
	if err != nil {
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
