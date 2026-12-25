package tests

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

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
		<-p.prompted
		<-p.started
		go prompt()
		<-p.prompted
		want := acp.StopReasonEndTurn
		if cancelled {
			want = acp.StopReasonCancelled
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

// An error answer has no usage field of its own.
func TestACPErrorCarriesUsage(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	m := newModel(t, use("bash", map[string]any{"command": "true"})) // then a 400
	conn, stop := startACP(t, m, &parent{answer: "once"})
	defer stop()
	s, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"totalTokens":5`, ""} { // the second prompt used nothing
		_, err = conn.Prompt(ctx, acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
		if err == nil || !strings.Contains(err.Error(), "400 Bad Request") || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "usage") != (want != "") {
			t.Errorf("err %v, want %s", err, want)
		}
	}
}

func TestTurnLimitEndsWithASummary(t *testing.T) {
	t.Parallel()
	var replies []string
	for i := range 100 {
		replies = append(replies, use("bash", map[string]any{"command": fmt.Sprint("echo ", i)}))
	}
	replies = append(replies, say("Half done."))
	stdout, stderr, err := output(agenth(newModel(t, replies...), "-no-sandbox", "-p", "x", "-C", t.TempDir()))
	if err == nil || stdout != "Half done.\n" || !strings.HasSuffix(stderr, "agenth: error: stopped after 100 turns\n") {
		t.Errorf("stdout %q, err %v, stderr %.300q", stdout, err, stderr)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	p := &parent{answer: "always"}
	conn, stop := startACP(t, newModel(t, replies...), p)
	defer stop()
	go func() { // the parent tells of each call, and waits until that is read
		for range 100 {
			<-p.started
		}
	}()
	s, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil || r.StopReason != acp.StopReasonMaxTurnRequests || p.text != "Half done.\n\nstopped after 100 turns" {
		t.Errorf("stop %q, err %v, text %q", r.StopReason, err, p.text)
	}
}

// A spent time budget is no cancel: the parent would not learn that the work is unfinished.
func TestACPTimeBudget(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	m := newModel(t, use("bash", map[string]any{"command": "sleep 20"}), say("next"))
	p := &parent{answer: "once"}
	conn, stop := startACP(t, m, p, "AGENTH_RUN_SECONDS=1")
	defer stop()
	s, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []acp.StopReason{acp.StopReasonMaxTurnRequests, acp.StopReasonEndTurn} { // each prompt has its own budget
		if r, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("go")}}); err != nil || r.StopReason != want {
			t.Errorf("stop %q, err %v; want %q", r.StopReason, err, want)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if want := "stopped: the run used up its time budgetnext"; p.text != want || !slices.Contains(p.updates, "failed") {
		t.Errorf("text %q, updates %q", p.text, p.updates)
	}
}
