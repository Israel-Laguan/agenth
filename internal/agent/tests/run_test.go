package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Israel-Laguan/agenth/internal/agent"
	"github.com/Israel-Laguan/agenth/internal/llm"
	llmtests "github.com/Israel-Laguan/agenth/internal/llm/tests"
	"github.com/Israel-Laguan/agenth/internal/tools"
)

func callOf(tool string, args any) string {
	raw, _ := json.Marshal(args)
	return fmt.Sprintf(`{"choices":[{"message":{"content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":%q,"arguments":%q}}]}}],"usage":{"prompt_tokens":60,"completion_tokens":40,"total_tokens":100}}`, tool, raw)
}

func bashOf(command string) string { return callOf("bash", map[string]any{"command": command}) }

func session(t *testing.T, client llm.Client) (*agent.Session, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := agent.NewSession(context.Background(), client, agent.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, dir
}

func TestTokensOfFailedTriesCount(t *testing.T) {
	failed := `{"choices":[{"finish_reason":"error","message":{}}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`
	client, _ := llmtests.Serve(t, failed, failed, strings.Replace(failed, "error", "stop", 1), `{"choices":[{"message":{"content":"ok"}}]}`)
	s, _ := session(t, client)
	if _, err := s.Run(context.Background(), "x", agent.Observer{}); err != nil || s.Tokens != 15 || s.InputTokens != 9 || s.OutputTokens != 6 {
		t.Errorf("tokens %d = %d + %d, err %v", s.Tokens, s.InputTokens, s.OutputTokens, err)
	}
}

// The server's limit is far below ours, and one turn alone is over it.
func TestTooLongHistoryShrinks(t *testing.T) {
	const limit = 20_000
	n, refused := 0, 0
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch body, _ := io.ReadAll(r.Body); {
		case len(body) > limit:
			refused++
			http.Error(w, `{"error":{"message":"This model's maximum context length is 8192 tokens."}}`, http.StatusBadRequest)
		case n < 3:
			n++
			_, _ = fmt.Fprint(w, bashOf(fmt.Sprintf("echo first; seq %d 9999; echo last", n)))
		default:
			_, _ = fmt.Fprint(w, `{"choices":[{"message":{"content":"done"}}]}`)
		}
	}))
	defer web.Close()
	for _, tokens := range []int{100_000, 5_000} { // a wrong and a right setting
		n, refused = 0, 0
		s, _ := session(t, llm.Client{BaseURL: web.URL, ContextTokens: tokens})
		for range 2 {
			if out, err := s.Run(context.Background(), "x", agent.Observer{}); err != nil || out != "done" {
				t.Fatalf("%d: %q, %v", tokens, out, err)
			}
		}
		if (refused == 0) != (tokens == 5_000) {
			t.Errorf("%d: %d requests refused", tokens, refused)
		}
		refused = 0 // the history that is left fits
		if _, err := s.Run(context.Background(), "x", agent.Observer{}); err != nil || refused != 0 {
			t.Errorf("%d: %d requests refused after it shrank, err %v", tokens, refused, err)
		}
	}
	// What cannot shrink fails instead of asking forever.
	refused = 0
	s, _ := session(t, llm.Client{BaseURL: web.URL})
	if _, err := s.Run(context.Background(), strings.Repeat("x", limit), agent.Observer{}); !errors.Is(err, llm.ErrTooLong) || refused != 1 {
		t.Errorf("err %v, %d requests", err, refused)
	}
}

func TestRepeatsAndBudgetStopARun(t *testing.T) {
	var alternating []string
	for i := range 40 {
		alternating = append(alternating, bashOf([]string{"echo tests ok 0.00$((RANDOM % 10))s", "true", "echo end"}[i%3]))
	}
	client, got := llmtests.Serve(t, alternating...)
	s, _ := session(t, client)
	if _, err := s.Run(context.Background(), "x", agent.Observer{}); !errors.Is(err, agent.ErrRepeating) || len(*got) != 13 {
		t.Errorf("err %v after %d requests", err, len(*got))
	} else if n := strings.Count((*got)[12], "You are repeating"); n != 1 {
		t.Errorf("warned %d times", n)
	}
	client, got = llmtests.Serve(t, alternating...)
	client.RunTokens = 250
	s, _ = session(t, client)
	for i := range 2 { // each run has its own budget
		if _, err := s.Run(context.Background(), "x", agent.Observer{}); !errors.Is(err, llm.ErrRunTokens) || len(*got) != 3*(i+1) {
			t.Errorf("run %d: err %v after %d requests", i, err, len(*got))
		}
	}
}

// Times are left out only to compare two runs of the same tests.
func TestModelSeesTheTimesInTestOutput(t *testing.T) {
	client, got := llmtests.Serve(t, bashOf("printf 'test: want 1m%s, see k%s.yaml' $((29 + 1))s $((7 + 1))s"))
	s, _ := session(t, client)
	if _, err := s.Run(context.Background(), "x", agent.Observer{}); err != nil || !strings.Contains((*got)[1], "test: want 1m30s, see k8s.yaml") {
		t.Errorf("err %v, the model got %s", err, (*got)[1])
	}
}

func TestBudgetStopsRetries(t *testing.T) {
	failed := `{"choices":[{"finish_reason":"error","message":{}}],"usage":{"total_tokens":100}}`
	client, got := llmtests.Serve(t, failed, failed, failed)
	client.RunTokens = 150
	s, _ := session(t, client)
	if _, err := s.Run(context.Background(), "x", agent.Observer{}); !errors.Is(err, llm.ErrRunTokens) || len(*got) != 2 || s.Tokens != 200 {
		t.Errorf("err %v after %d requests and %d tokens", err, len(*got), s.Tokens)
	}
}

// A retry with a shorter history counts what the failed tries before it used.
func TestBudgetCountsTriesBeforeAShrink(t *testing.T) {
	broken := `{"choices":[{"finish_reason":"error","message":{}}],"usage":{"total_tokens":40}}`
	client, got := llmtests.Serve(t, bashOf("seq 9999"), broken, "413|too long", broken, broken)
	client.RunTokens = 150
	s, _ := session(t, client)
	if _, err := s.Run(context.Background(), "x", agent.Observer{}); !errors.Is(err, llm.ErrRunTokens) || len(*got) != 4 {
		t.Errorf("err %v after %d requests and %d tokens", err, len(*got), s.Tokens)
	}
}

// Runs that repeat calls but still get somewhere.
func TestWorkIsNotTakenForRepeats(t *testing.T) {
	edits := []string{bashOf("seq 9 > f")}
	for i := range 9 {
		edits = append(edits, bashOf(fmt.Sprintf("sed -i s/%d/x$RANDOM/ f", i+1)), bashOf("true"), bashOf("echo ok"))
	}
	reads := []string{bashOf("echo a > a; echo b > b; echo c > c; echo d > d; echo e > e")}
	for i := range 12 {
		reads = append(reads, callOf("read_file", map[string]string{"path": string(rune('a' + i%6))}))
	}
	var polls []string
	for range 12 {
		polls = append(polls, bashOf("sleep 0.01; echo not yet"), bashOf("sleep 0.01; echo not yet"), bashOf("echo no log"))
	}
	timed := []string{bashOf("for i in {1..14}; do echo ok > ${i}ms.txt; done")}
	for i := range 14 {
		timed = append(timed, callOf("read_file", map[string]string{"path": fmt.Sprintf("%dms.txt", i+1)}))
	}
	// The log is in .git, as a change to any other file is progress of its own.
	elapsed := slices.Repeat([]string{bashOf("mkdir -p .git; echo >> .git/log; echo elapsed $(wc -l < .git/log)s"), bashOf("true")}, 14)
	for name, calls := range map[string][]string{
		"files named like a time": timed, "a status with a time": elapsed,
		"edits by command": edits, "files read again": reads, "waiting": polls,
		"waiting with one call": slices.Repeat(polls[:1], 6),
		"waiting for a file":    append(slices.Repeat([]string{bashOf("sleep 0.01; cat result")}, 4), bashOf("true")),
	} {
		client, _ := llmtests.Serve(t, calls...)
		s, _ := session(t, client)
		if out, err := s.Run(context.Background(), "x", agent.Observer{}); err != nil || out != "done" {
			t.Errorf("%s: %q, %v", name, out, err)
		}
	}
}

func TestRefusedCallsAreShown(t *testing.T) {
	bad := strings.Replace(callOf("bash", 1), `"arguments":"1"`, `"arguments":"{\"command\": \"ec"`, 1)
	cut := strings.Replace(callOf("write_file", map[string]any{"path": "f", "content": "ha"}), `}],"usage"`, `,"finish_reason":"length"}],"usage"`, 1)
	client, _ := llmtests.Serve(t, bad, callOf("nope", map[string]any{}), cut)
	s, dir := session(t, client)
	var seen []string
	_, err := s.Run(context.Background(), "x", agent.Observer{
		ToolStart: func(_ string, tool tools.Tool, args json.RawMessage) {
			if !json.Valid(args) {
				t.Errorf("%s shown with invalid JSON %s", tool.Name, args)
			}
			seen = append(seen, tool.Title)
		},
		ToolEnd: func(_, output string, failed bool) { seen = append(seen, fmt.Sprint(failed, " ", output[:20])) },
	})
	want := "[bash true error: arguments are nope true error: unknown tool  write_file true error: your reply wa]"
	if fmt.Sprint(seen) != want || err != nil {
		t.Errorf("err %v, seen %q", err, seen)
	}
	if _, err := os.Stat(filepath.Join(dir, "f")); err == nil {
		t.Error("the cut call ran")
	}
}

func TestRefusalLeavesANote(t *testing.T) {
	filtered := `{"choices":[{"finish_reason":"content_filter","message":{"content":"no"}}]}`
	client, got := llmtests.Serve(t, callOf("write_file", map[string]any{"path": "f", "content": "x"}), filtered, filtered)
	s, _ := session(t, client)
	for i, noted := range []bool{false, true, true, false} { // the third follows a refusal of the second
		_, err := s.Run(context.Background(), fmt.Sprint("prompt ", i), agent.Observer{})
		last := (*got)[len(*got)-1]
		if errors.Is(err, agent.ErrRefused) != (i < 2) || i != 3 && strings.Contains(last, "Files it changed") != noted {
			t.Errorf("prompt %d: err %v, request %s", i, err, last)
		}
	}
	if s.Forgot() {
		t.Error("the note is still due")
	}
}

func TestOddCalls(t *testing.T) {
	object := strings.Replace(bashOf("x"), `"{\"command\":\"x\"}"`, `{"command":"echo from an object"}`, 1)
	noID := strings.Replace(bashOf("echo no id"), `"id":"c1",`, "", 1)
	client, got := llmtests.Serve(t, object, noID)
	s, _ := session(t, client)
	if _, err := s.Run(context.Background(), "x", agent.Observer{}); err != nil {
		t.Fatal(err)
	}
	last := (*got)[len(*got)-1]
	if !strings.Contains(last, `from an object\n`) || !strings.Contains(last, `"arguments":"{\"command\":\"echo from an object\"}"`) {
		t.Errorf("request %s", last)
	}
	var sent struct{ Messages []llm.Message }
	if err := json.Unmarshal([]byte(last), &sent); err != nil || len(sent.Messages) != 6 {
		t.Fatalf("%d messages, err %v", len(sent.Messages), err)
	}
	id := sent.Messages[4].ToolCalls[0].ID
	if len(id) != 9 || sent.Messages[5].ToolCallID != id {
		t.Errorf("id %q, result for %q", id, sent.Messages[5].ToolCallID)
	}
}

func TestCutThinkingIsNoAnswer(t *testing.T) {
	client, _ := llmtests.Serve(t, `{"choices":[{"finish_reason":"length","message":{"content":null,"reasoning":"maybe"}}]}`)
	s, _ := session(t, client)
	if out, err := s.Run(context.Background(), "x", agent.Observer{}); out != "" || !errors.Is(err, agent.ErrMaxTokens) {
		t.Errorf("%q, %v", out, err)
	}
}

// Only a command that ran can leave the work unverified.
func TestBadArgumentsRunNoCommand(t *testing.T) {
	client, got := llmtests.Serve(t, callOf("bash", map[string]any{}))
	s, _ := session(t, client)
	if _, err := s.Run(context.Background(), "x", agent.Observer{}); err != nil || len(*got) != 2 {
		t.Errorf("err %v, %d requests", err, len(*got))
	}
}

// A refused test command leaves the work as unverified as a failed one.
func TestRefusedLastCommandIsNoSuccess(t *testing.T) {
	client, _ := llmtests.Serve(t, bashOf("true"), callOf("bash", map[string]any{"command": "false", "description": "Run tests"}))
	s, _ := session(t, client)
	if _, err := s.Run(context.Background(), "x", agent.Observer{}); !errors.Is(err, agent.ErrCommandFailed) {
		t.Errorf("err %v", err)
	}
}

// A check that was cut short found nothing, so it is no sign of work.
func TestCancelInTheChangeCheckIsNoSuccess(t *testing.T) {
	client, _ := llmtests.Serve(t)
	s, err := agent.NewSession(context.Background(), client, agent.Options{Dir: t.TempDir(), RequireChange: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := s.Run(ctx, "x", agent.Observer{Text: func(string) { cancel() }}); !errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
}

// A cancel during the last call is seen right after it, before the repeat check.
func TestCancelInTheLastRepeatCheck(t *testing.T) {
	const turns = turnLimit
	var calls []string
	for i := range turns {
		if i%33 == 0 { // the first, two repeats, and the last turn
			calls = append(calls, bashOf("echo again"))
		} else {
			calls = append(calls, bashOf(fmt.Sprint("echo ", i)))
		}
	}
	client, got := llmtests.Serve(t, calls...)
	s, _ := session(t, client)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := 0
	_, err := s.Run(ctx, "x", agent.Observer{ToolEnd: func(string, string, bool) {
		if ended++; ended == turns {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) || len(*got) != turns {
		t.Errorf("err %v after %d requests", err, len(*got))
	}
}

// turnLimit is maxTurns of the agent.
const turnLimit = 100

func busyTurns() (calls []string) {
	calls = []string{bashOf("seq 99")} // something to remove from a history that is too long
	for i := range turnLimit - 1 {
		calls = append(calls, bashOf(fmt.Sprint("echo ", i)))
	}
	return calls
}

func TestSummaryAtTheTurnLimit(t *testing.T) {
	const answer = `{"choices":[{"message":{"content":"half done"}}]}`
	call := callOf("write_file", map[string]any{"path": "f", "content": "x"})
	for name, c := range map[string]struct {
		last     []string
		budget   int
		text     string
		requests int
	}{
		"a summary":           {[]string{answer}, 0, "half done", turnLimit + 1},
		"text and a call":     {[]string{strings.Replace(call, `"content":null`, `"content":"half done"`, 1)}, 0, "half done", turnLimit + 1},
		"only a call":         {[]string{strings.Replace(call, `"content":null`, `"content":null,"reasoning":"hmm"`, 1)}, 0, "", turnLimit + 1},
		"refused":             {[]string{"400|no"}, 0, "", turnLimit + 1},
		"filtered":            {[]string{strings.Replace(answer, `{"message"`, `{"finish_reason":"content_filter","message"`, 1)}, 0, "", turnLimit + 1},
		"budget is used up":   {nil, turnLimit * 100, "", turnLimit},
		"too long once":       {[]string{"413|too long", answer}, 0, "half done", turnLimit + 2},
		"budget is almost up": {[]string{answer}, turnLimit*100 + 1, "half done", turnLimit + 1},
	} {
		client, got := llmtests.Serve(t, append(busyTurns(), c.last...)...)
		client.RunTokens = c.budget
		client.Params = map[string]json.RawMessage{"top_p": json.RawMessage("1")}
		s, dir := session(t, client)
		text, err := s.Run(context.Background(), "x", agent.Observer{})
		if text != c.text || !errors.Is(err, agent.ErrMaxTurns) || len(*got) != c.requests {
			t.Errorf("%s: %q, err %v, %d requests", name, text, err, len(*got))
		}
		if _, err := os.Stat(filepath.Join(dir, "f")); err == nil {
			t.Errorf("%s: the call in the last reply ran", name)
		}
		if last := (*got)[len(*got)-1]; c.requests > turnLimit {
			for _, want := range []string{`"tool_choice":"none"`, `"tools":[`, `"top_p":1`, "has used all its turns"} {
				if !strings.Contains(last, want) {
					t.Errorf("%s: the last request lacks %s", name, want)
				}
			}
		}
		// The session goes on, with tools and without an unanswered call.
		if text, err := s.Run(context.Background(), "go on", agent.Observer{}); err != nil || text != "done" {
			t.Errorf("%s: next prompt: %q, %v", name, text, err)
		}
		if last := (*got)[len(*got)-1]; c.text == "" && name != "only a call" && strings.Contains(last, "has used all its turns") {
			t.Errorf("%s: the next prompt is told that no tools run", name)
		}
		if last := (*got)[len(*got)-1]; strings.Contains(last, "tool_choice") || strings.Contains(last, "write_file\",\"arguments") ||
			strings.Count(last, `"tool_calls"`) != strings.Count(last, `"tool_call_id"`) {
			t.Errorf("%s: next request %s", name, last)
		}
	}
}

func TestCancelInTheSummary(t *testing.T) {
	client, _ := llmtests.Serve(t, busyTurns()...)
	s, _ := session(t, client)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	asked := 0
	text, err := s.Run(ctx, "x", agent.Observer{Asked: func(time.Duration, int, int) {
		if asked++; asked == turnLimit+1 {
			cancel()
		}
	}})
	if text != "" || !errors.Is(err, context.Canceled) {
		t.Errorf("%q, %v", text, err)
	}
}

// The time budget also stops what is still running, and says that it did.
func TestTimeBudgetStopsARun(t *testing.T) {
	hang := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer hang.Close()
	busy, _ := llmtests.Serve(t, "503|busy", "503|busy") // waits before it asks again
	command, _ := llmtests.Serve(t, bashOf("(sleep 2; touch survived) & wait"))
	ask, _ := llmtests.Serve(t, bashOf("touch survived"))
	late, _ := llmtests.Serve(t, callOf("write_file", map[string]any{"path": "survived", "content": "x"}))
	var failing []string // the budget ends the last call that may fail
	for i := range 9 {
		failing = append(failing, bashOf(fmt.Sprintf("exit %d", i+1)))
	}
	failures, _ := llmtests.Serve(t, append(failing, bashOf("sleep 20"))...)
	unlimited, _ := llmtests.Serve(t)
	for name, client := range map[string]llm.Client{
		"request": {BaseURL: hang.URL}, "retry": busy, "command": command, "permission": ask, "failures": failures, "late permission": late,
	} {
		if name == "retry" {
			llm.RetryDelay = time.Minute // Serve sets it back
		}
		client.RunTime = 500 * time.Millisecond
		s, dir := session(t, client)
		result := ""
		obs := agent.Observer{ToolEnd: func(_, output string, _ bool) { result = output }}
		if name == "permission" {
			obs.Allow = func(ctx context.Context, _ string, _ tools.Tool, _ json.RawMessage) (bool, error) {
				<-ctx.Done()
				return false, ctx.Err()
			}
		}
		if name == "late permission" {
			obs.Allow = func(ctx context.Context, _ string, _ tools.Tool, _ json.RawMessage) (bool, error) {
				<-ctx.Done()
				return true, nil
			}
		}
		start := time.Now()
		_, err := s.Run(context.Background(), "x", obs)
		if err != llm.ErrRunTime || time.Since(start) > 5*time.Second {
			t.Errorf("%s: err %v after %s", name, err, time.Since(start))
		}
		if name == "command" {
			if !strings.Contains(result, "time budget") || strings.Contains(result, "killed after") {
				t.Errorf("the command's result is %q", result)
			}
			time.Sleep(2 * time.Second)
		}
		if _, err := os.Stat(filepath.Join(dir, "survived")); err == nil {
			t.Errorf("%s: the command went on", name)
		}
	}
	// Each run has its own budget, and a cancel is still one.
	unlimited.RunTime = time.Minute
	s, _ := session(t, unlimited)
	if text, err := s.Run(context.Background(), "x", agent.Observer{}); err != nil || text != "done" {
		t.Errorf("in time: %q, %v", text, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Run(ctx, "x", agent.Observer{}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}
