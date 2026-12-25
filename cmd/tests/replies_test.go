package tests

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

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
	joined := `"content":[{"thinking":[{"type":"text","text":"hmm"}],"type":"thinking"},{"text":"42","type":"text"}]` // it came in pieces
	if n := strings.Count(m.last(), joined); n != 2 {
		t.Errorf("%d lists sent back, want 2: %s", n, m.last())
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.text != "42\n\n42bye" {
		t.Errorf("text %q", p.text)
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
	for _, want := range []string{`"reasoning":"why"`, `"reasoning_content":""`, `"reasoning_details":[{"data":"abc","type":"x"}]`, `"extra_content":{"google":{"thought_signature":"sig"}}`} {
		if !strings.Contains(m.last(), want) {
			t.Errorf("request lacks %s: %s", want, m.last())
		}
	}
}
