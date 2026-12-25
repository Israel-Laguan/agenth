package tests

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

// raw talks to agenth without the SDK's client, which would not send such messages.
type raw struct {
	io.Writer
	replies *bufio.Scanner
}

// answer returns the next message that is not a notification, so it has an id.
func (r raw) answer(t *testing.T) string {
	t.Helper()
	for r.replies.Scan() {
		if line := r.replies.Text(); strings.Contains(line, `"id":`) && !strings.Contains(line, `"method":"session/update"`) {
			return line
		}
	}
	t.Fatal("agenth ended")
	return ""
}

func startRaw(t *testing.T, m *fakeModel, dir string) (raw, string) {
	t.Helper()
	cmd := agenth(m)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Only for a hang: with -race, the 10 MB messages alone take 13 s on an idle machine.
	timer := time.AfterFunc(2*time.Minute, func() { _ = cmd.Process.Kill() })
	t.Cleanup(func() {
		_ = in.Close()
		_ = cmd.Wait()
		timer.Stop()
	})
	r := raw{in, bufio.NewScanner(out)}
	_, _ = fmt.Fprintf(r, `{"jsonrpc":"2.0","id":0,"method":"session/new","params":{"cwd":%q,"mcpServers":[]}}`+"\n", dir)
	var made struct {
		Result struct{ SessionID string }
	}
	if err := json.Unmarshal([]byte(r.answer(t)), &made); err != nil || made.Result.SessionID == "" {
		t.Fatalf("no session: %v", err)
	}
	return r, made.Result.SessionID
}

func TestACPBadInput(t *testing.T) {
	t.Parallel()
	r, session := startRaw(t, newModel(t, say("ok")), t.TempDir())
	long := strings.Repeat("<", 11<<20)
	for _, c := range []struct{ send, want string }{
		{`{"jsonrpc":`, `"code":-32700`},
		{`[1]`, `"code":-32600`},
		{`{"jsonrpc":"2.0","id":7,"method":"session/prompt","params":{"x":"` + long + `"}}`, `"id":7`},
		{`{"jsonrpc":"2.0","id":8,"method":"session/prompt","params":{"sessionId":"none","prompt":[{"type":"text","text":"x"}]}}`, `unknown session`},
		{"", ""},
		// Short enough, but not once U+2028 is escaped.
		{`{"jsonrpc":"2.0","id":10,"method":"session/prompt","params":{"sessionId":"` + session + `","_meta":{"x":"` + strings.Repeat("\u2028", 2<<20) + `"},"prompt":[{"type":"text","text":"x"}]}}`, `"id":10,`},
		// Just short enough, and still so with what agenth adds.
		{`{"jsonrpc":"2.0","id":9,"method":"session/prompt","params":{"sessionId":"` + session + `","_meta":null,"prompt":[{"type":"text","text":"` + long[:10<<20-2000] + `"}]}}`, `"stopReason":"end_turn"`},
	} {
		_, _ = fmt.Fprintln(r, c.send)
		if c.want == "" {
			continue
		}
		if got := r.answer(t); !strings.Contains(got, c.want) {
			t.Errorf("sent %.60s: got %.300s", c.send, got)
		}
	}
}

// A parent may close the input right behind its last request.
func TestACPAnswersBeforeItEnds(t *testing.T) {
	t.Parallel()
	m := newModel(t)
	var tries sync.WaitGroup
	for range 20 {
		tries.Go(func() {
			cmd := agenth(m)
			cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}` + "\n" +
				`{"jsonrpc":"2.0","id":2,"method":"session/close","params":{"sessionId":"none"}}` + "\n")
			stdout, stderr, err := output(cmd)
			if err != nil || !strings.Contains(stdout, `"protocolVersion":1`) || !strings.Contains(stdout, "unknown session") {
				t.Errorf("stdout %q, stderr %q, err %v", stdout, stderr, err)
			}
		})
	}
	tries.Wait()
}

// Without a pause, the SDK alone cancels a prompt that waits for another, and
// answers some of those cancelled by their request with an error.
func TestACPCancelRightBehindItsPrompt(t *testing.T) {
	t.Parallel()
	var replies []string
	for range 120 { // a cancelled prompt may have asked already
		replies = append(replies, say("ran"))
	}
	m := newModel(t, replies...)
	answer := m.Config.Handler
	m.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond) // so no prompt is done before its cancel
		answer.ServeHTTP(w, r)
	})
	r, session := startRaw(t, m, t.TempDir())
	prompt := func(id int) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"x"}]}}`+"\n", id, session)
	}
	cancel := fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":%q}}`+"\n", session)
	for i := range 60 {
		cancel := cancel
		if i%2 == 1 {
			cancel = fmt.Sprintf(`{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":%d}}`+"\n", 2*i+1)
		}
		// The second prompt came after the cancel, so it runs.
		_, _ = io.WriteString(r, prompt(2*i+1)+cancel+prompt(2*i+2))
		for range 2 {
			var got struct {
				ID     int
				Result struct{ StopReason string }
			}
			_ = json.Unmarshal([]byte(r.answer(t)), &got)
			if want := []string{"end_turn", "cancelled"}[got.ID%2]; got.Result.StopReason != want {
				t.Fatalf("round %d: prompt %d ended with %q, want %q", i, got.ID, got.Result.StopReason, want)
			}
		}
	}
}

// A parent can also cancel a prompt by its request's id. The next one runs.
func TestACPCancelByRequest(t *testing.T) {
	t.Parallel()
	m := newModel(t, use("bash", map[string]any{"command": "true"}), say("next"))
	answer := m.Config.Handler
	// Either waiting prompt can be the next to run, also before the cancel for "last" is sent.
	m.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"content":"last"}]`)) {
			<-r.Context().Done()
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		answer.ServeHTTP(w, r)
	})
	r, session := startRaw(t, m, t.TempDir())
	prompt := `{"jsonrpc":"2.0","id":%s,"method":"session/prompt","params":{"sessionId":"` + session + `","prompt":[{"type":"text","text":"%s"}]}}` + "\n"
	_, _ = fmt.Fprintf(r, prompt, `"p"`, "first")
	_ = r.answer(t) // it asks to run the command
	_, _ = fmt.Fprintf(r, prompt, "2.0", "next")
	// The first is a request, which cancels nothing. The second spells the id in another way.
	_, _ = io.WriteString(r, `{"jsonrpc":"2.0","id":3,"method":"$/cancel_request","params":{"requestId":2}}`+"\n")
	_, _ = io.WriteString(r, `{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":"\u0070"}}`+"\n")
	_, _ = fmt.Fprintf(r, prompt, "5", "last")
	_, _ = io.WriteString(r, `{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":5.0}}`+"\n")
	got := r.answer(t) + r.answer(t) + r.answer(t) + r.answer(t) // in any order
	for _, want := range []string{`"id":3,"error"`, `"id":"p","result":{"stopReason":"cancelled"`, `"id":2.0,"result":{"stopReason":"end_turn"`, `"id":5,"result":{"stopReason":"cancelled"`} {
		if !strings.Contains(got, want) {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestACPShowsProgress(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	thinking := strings.Replace(use("bash", map[string]any{"command": "true"}), `{`, `{"reasoning":"hmm",`, 1)
	m := newModel(t, "503", thinking, say("done"))
	p := &parent{answer: "once"}
	conn, stop := startACP(t, m, p)
	defer stop()
	s, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("go")}}); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	want := "[model API: 503 Service Unavailable: busy; trying again in 1s]\n|hmm|in_progress|completed"
	if got := strings.Join(p.updates, "|"); got != want || p.text != "done" {
		t.Errorf("updates %q, text %q", got, p.text)
	}
}

// Neither a new process group nor kill -9 lets a command outlive agenth.
func TestKilledAgenthLeavesNothing(t *testing.T) {
	if _, err := os.Stat("/proc/self/environ"); err != nil {
		t.Skip("needs /proc")
	}
	t.Parallel()
	dir := t.TempDir()
	m := newModel(t, use("bash", map[string]any{"command": "setsid sleep 60 >/dev/null 2>&1 & sleep 60 >/dev/null 2>&1 & sleep 0.2; pgrep -s $! >/dev/null; echo $(jobs -p) > pids.tmp; mv pids.tmp pids; sleep 60"}))
	cmd := agenth(m, "-no-sandbox", "-p", "x", "-C", dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var pids []string
	for i := 0; len(pids) == 0 && i < 200; i++ {
		time.Sleep(20 * time.Millisecond)
		data, _ := os.ReadFile(filepath.Join(dir, "pids"))
		pids = strings.Fields(string(data))
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	alive := func(pid string) bool {
		env, err := os.ReadFile("/proc/" + pid + "/environ")
		return err == nil && len(env) > 0
	}
	if len(pids) != 2 {
		t.Fatalf("pids %q", pids)
	}
	for _, pid := range pids {
		for i := 0; alive(pid) && i < 200; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		if alive(pid) {
			t.Errorf("process %s lives on", pid)
		}
	}
}
