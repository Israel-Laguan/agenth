package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	llmtests "github.com/Israel-Laguan/agenth/internal/llm/tests"
)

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
		llmtests.Answer(w, body.Bytes(), fmt.Sprintf(`{"choices":[{"message":%s}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`, reply))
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

// parent is the ACP client side.
type parent struct {
	acp.Client // panics on anything the agent should not call
	mu         sync.Mutex
	answer     acp.PermissionOptionId
	asked      []string
	text       string
	updates    []string // thoughts and tool states, in order
	started    chan struct{}
	prompted   chan struct{} // a prompt was sent
}

// promptWriter tells of each prompt once it is sent. agenth reads in order.
type promptWriter struct {
	io.Writer
	sent chan struct{}
}

func (w promptWriter) Write(b []byte) (int, error) {
	n, err := w.Writer.Write(b)
	if bytes.Contains(b, []byte(`"method":"session/prompt"`)) {
		w.sent <- struct{}{}
	}
	return n, err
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

func startACP(t *testing.T, m *fakeModel, p *parent, env ...string) (*acp.ClientSideConnection, func()) {
	p.started, p.prompted = make(chan struct{}, 10), make(chan struct{}, 10)
	cmd := agenth(m)
	cmd.Env = append(cmd.Env, env...)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close() }) // ends agenth also after a fatal error
	conn := acp.NewClientSideConnection(p, promptWriter{in, p.prompted}, out)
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
