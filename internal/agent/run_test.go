package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// model answers with one body after another, then says "done".
func model(t *testing.T, replies ...string) (LLM, *[]string) {
	t.Helper()
	old := retryDelay
	retryDelay = time.Millisecond
	var got []string
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body strings.Builder
		_, _ = fmt.Fprint(&body, must(readAll(r)))
		got = append(got, body.String())
		reply := `{"choices":[{"message":{"content":"done"}}]}`
		if len(replies) > 0 {
			reply, replies = replies[0], replies[1:]
		}
		if status, rest, ok := strings.Cut(reply, "|"); ok {
			code := 0
			_, _ = fmt.Sscan(status, &code)
			w.WriteHeader(code)
			reply = rest
		}
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(func() { web.Close(); retryDelay = old })
	return LLM{BaseURL: web.URL}, &got
}

func readAll(r *http.Request) (string, error) {
	var raw json.RawMessage
	err := json.NewDecoder(r.Body).Decode(&raw)
	return string(raw), err
}

func must(s string, err error) string {
	if err != nil {
		panic(err)
	}
	return s
}

func callOf(tool string, args any) string {
	raw, _ := json.Marshal(args)
	return fmt.Sprintf(`{"choices":[{"message":{"content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":%q,"arguments":%q}}]}}],"usage":{"prompt_tokens":60,"completion_tokens":40,"total_tokens":100}}`, tool, raw)
}

func bashOf(command string) string { return callOf("bash", map[string]any{"command": command}) }

func session(t *testing.T, llm LLM) (*Session, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := NewSession(context.Background(), llm, Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, dir
}

func TestBrokenResponsesAreRetried(t *testing.T) {
	for name, reply := range map[string]string{
		"only an error":     `{"error":{"code":502,"message":"overloaded"}}`,
		"HTML":              `<html>Bad gateway</html>`,
		"nothing":           ``,
		"no choices":        `{"choices":[]}`,
		"timeout":           `408|slow`,
		"error, but stop":   `{"choices":[{"finish_reason":"stop","error":{"code":502},"message":{"content":"ha"}}]}`,
		"error, no details": `{"choices":[{"finish_reason":"error","message":{"content":"ha"}}]}`,
	} {
		llm, got := model(t, reply)
		if out, err := llm.complete(context.Background(), nil, nil); err != nil || *out.Choices[0].Message.Content != "done" || len(*got) != 2 {
			t.Errorf("%s: %d requests, err %v", name, len(*got), err)
		}
	}
	// A null error is none, and a reply agenth cannot read costs tokens each time.
	for name, reply := range map[string]string{"null error": `{"choices":[{"error":null,"message":{"content":"done"}}]}`, "odd shape": `{"choices":[{"message":{"content":[1]}}]}`} {
		llm, got := model(t, reply)
		if _, err := llm.complete(context.Background(), nil, nil); len(*got) != 1 {
			t.Errorf("%s: %d requests, err %v", name, len(*got), err)
		}
	}
}

func TestTokensOfFailedTriesCount(t *testing.T) {
	failed := `{"choices":[{"finish_reason":"error","message":{}}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`
	llm, _ := model(t, failed, failed, strings.Replace(failed, "error", "stop", 1), `{"choices":[{"message":{"content":"ok"}}]}`)
	s, _ := session(t, llm)
	if _, err := s.Run(context.Background(), "x", Observer{}); err != nil || s.Tokens != 15 || s.InputTokens != 9 || s.OutputTokens != 6 {
		t.Errorf("tokens %d = %d + %d, err %v", s.Tokens, s.InputTokens, s.OutputTokens, err)
	}
}

// The server's limit is far below ours, and one turn alone is over it.
func TestTooLongHistoryShrinks(t *testing.T) {
	const limit = 20_000
	n, refused := 0, 0
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch body := must(readAll(r)); {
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
		s, _ := session(t, LLM{BaseURL: web.URL, ContextTokens: tokens})
		for range 2 {
			if out, err := s.Run(context.Background(), "x", Observer{}); err != nil || out != "done" {
				t.Fatalf("%d: %q, %v", tokens, out, err)
			}
		}
		if (refused == 0) != (tokens == 5_000) {
			t.Errorf("%d: %d requests refused", tokens, refused)
		}
		if s.size() > limit {
			t.Errorf("%d: %d bytes", tokens, s.size())
		}
	}
	// What cannot shrink fails instead of asking forever.
	refused = 0
	s, _ := session(t, LLM{BaseURL: web.URL})
	if _, err := s.Run(context.Background(), strings.Repeat("x", limit), Observer{}); !errors.Is(err, errTooLong) || refused != 1 {
		t.Errorf("err %v, %d requests", err, refused)
	}
}

func TestRepeatsAndBudgetStopARun(t *testing.T) {
	var alternating []string
	for i := range 40 {
		alternating = append(alternating, bashOf([]string{"echo tests ok 0.00$((RANDOM % 10))s", "true", "echo end"}[i%3]))
	}
	llm, got := model(t, alternating...)
	s, _ := session(t, llm)
	if _, err := s.Run(context.Background(), "x", Observer{}); !errors.Is(err, ErrRepeating) || len(*got) != 13 {
		t.Errorf("err %v after %d requests", err, len(*got))
	} else if n := strings.Count((*got)[12], "You are repeating"); n != 1 {
		t.Errorf("warned %d times", n)
	}
	llm, got = model(t, alternating...)
	llm.RunTokens = 250
	s, _ = session(t, llm)
	for i := range 2 { // each run has its own budget
		if _, err := s.Run(context.Background(), "x", Observer{}); !errors.Is(err, ErrRunTokens) || len(*got) != 3*(i+1) {
			t.Errorf("run %d: err %v after %d requests", i, err, len(*got))
		}
	}
}

func TestBudgetStopsRetries(t *testing.T) {
	failed := `{"choices":[{"finish_reason":"error","message":{}}],"usage":{"total_tokens":100}}`
	llm, got := model(t, failed, failed, failed)
	llm.RunTokens = 150
	s, _ := session(t, llm)
	if _, err := s.Run(context.Background(), "x", Observer{}); !errors.Is(err, ErrRunTokens) || len(*got) != 2 || s.Tokens != 200 {
		t.Errorf("err %v after %d requests and %d tokens", err, len(*got), s.Tokens)
	}
}

// A retry with a shorter history counts what the failed tries before it used.
func TestBudgetCountsTriesBeforeAShrink(t *testing.T) {
	broken := `{"choices":[{"finish_reason":"error","message":{}}],"usage":{"total_tokens":40}}`
	llm, got := model(t, bashOf("seq 9999"), broken, "413|too long", broken, broken)
	llm.RunTokens = 150
	s, _ := session(t, llm)
	if _, err := s.Run(context.Background(), "x", Observer{}); !errors.Is(err, ErrRunTokens) || len(*got) != 4 {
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
		llm, _ := model(t, calls...)
		s, _ := session(t, llm)
		if out, err := s.Run(context.Background(), "x", Observer{}); err != nil || out != "done" {
			t.Errorf("%s: %q, %v", name, out, err)
		}
	}
}

func TestRefusedCallsAreShown(t *testing.T) {
	bad := strings.Replace(callOf("bash", 1), `"arguments":"1"`, `"arguments":"{\"command\": \"ec"`, 1)
	cut := strings.Replace(callOf("write_file", map[string]any{"path": "f", "content": "ha"}), `}],"usage"`, `,"finish_reason":"length"}],"usage"`, 1)
	llm, _ := model(t, bad, callOf("nope", map[string]any{}), cut)
	s, dir := session(t, llm)
	var seen []string
	_, err := s.Run(context.Background(), "x", Observer{
		ToolStart: func(_ string, tool Tool, args json.RawMessage) {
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
	llm, got := model(t, callOf("write_file", map[string]any{"path": "f", "content": "x"}), filtered, filtered)
	s, _ := session(t, llm)
	for i, noted := range []bool{false, true, true, false} { // the third follows a refusal of the second
		_, err := s.Run(context.Background(), fmt.Sprint("prompt ", i), Observer{})
		last := (*got)[len(*got)-1]
		if errors.Is(err, ErrRefused) != (i < 2) || i != 3 && strings.Contains(last, "Files it changed") != noted {
			t.Errorf("prompt %d: err %v, request %s", i, err, last)
		}
	}
	if s.forgot {
		t.Error("the note is still due")
	}
}

func TestOddCalls(t *testing.T) {
	object := strings.Replace(bashOf("x"), `"{\"command\":\"x\"}"`, `{"command":"echo from an object"}`, 1)
	noID := strings.Replace(bashOf("echo no id"), `"id":"c1",`, "", 1)
	llm, got := model(t, object, noID)
	s, _ := session(t, llm)
	if _, err := s.Run(context.Background(), "x", Observer{}); err != nil {
		t.Fatal(err)
	}
	last := (*got)[len(*got)-1]
	if !strings.Contains(last, `from an object\n`) || !strings.Contains(last, `"arguments":"{\"command\":\"echo from an object\"}"`) {
		t.Errorf("request %s", last)
	}
	id := s.messages[4].ToolCalls[0].ID
	if len(id) != 9 || s.messages[5].ToolCallID != id {
		t.Errorf("id %q, result for %q", id, s.messages[5].ToolCallID)
	}
}

func TestToolArguments(t *testing.T) {
	left := &groups{}
	run := func(args string) (string, error) {
		return runBash(context.Background(), t.TempDir(), nil, left, []byte(args))
	}
	for _, args := range []string{`{}`, `null`, `{"cmd":"ls"}`, `{"command":"ls","timeout_seconds":"soon"}`} {
		if _, err := run(args); !errors.Is(err, errBadArgs) {
			t.Errorf("%s: err %v", args, err)
		}
	}
	for _, seconds := range []string{`"1"`, `1.0`, `0.5`} {
		if _, err := run(`{"command":"sleep 5","timeout_seconds":` + seconds + `}`); err == nil || !strings.Contains(err.Error(), "killed after") {
			t.Errorf("%s: err %v", seconds, err)
		}
	}
	// Only a command that ran can leave the work unverified.
	llm, got := model(t, callOf("bash", map[string]any{}))
	s, dir := session(t, llm)
	if _, err := s.Run(context.Background(), "x", Observer{}); err != nil || len(*got) != 2 {
		t.Errorf("err %v, %d requests", err, len(*got))
	}
	_ = os.WriteFile(filepath.Join(dir, "f"), []byte("one"), 0o600)
	if _, err := editFile(s.root, dir, []byte(`{"path":"f","old":"one","new":"one"}`)); err == nil {
		t.Error("an edit that changes nothing succeeded")
	}
}

func TestCutThinkingIsNoAnswer(t *testing.T) {
	llm, _ := model(t, `{"choices":[{"finish_reason":"length","message":{"content":null,"reasoning":"maybe"}}]}`)
	s, _ := session(t, llm)
	if out, err := s.Run(context.Background(), "x", Observer{}); out != "" || !errors.Is(err, ErrMaxTokens) {
		t.Errorf("%q, %v", out, err)
	}
}

// A server lasts for the session, so that later commands can use it.
func TestBackgroundCommandsEndWithTheSession(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("needs /proc")
	}
	for _, command := range []string{"sleep 60 & echo $!", "sleep 60 >/dev/null 2>&1 & echo $!", "setsid sleep 60 & echo $!"} {
		llm, _ := model(t, bashOf(command))
		s, _ := session(t, llm)
		out := ""
		if _, err := s.Run(context.Background(), "x", Observer{ToolEnd: func(_, o string, failed bool) {
			out = o
			if failed {
				t.Errorf("%s failed: %s", command, o)
			}
		}}); err != nil {
			t.Fatal(err)
		}
		pid, _, _ := strings.Cut(out, "\n")
		if alive(pid) != true || !strings.Contains(out, "until the session ends") && !strings.Contains(out, "when the session ends") {
			t.Errorf("%s: alive %v, output %q", command, alive(pid), out)
		}
		_ = s.Close()
		for i := 0; alive(pid) && i < 100; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		if alive(pid) {
			t.Errorf("%s: outlived the session", command)
		}
	}
}

// What a command left may end long before the session. Its group's number must
// not go to another program by then, as the session kills that group.
func TestEndedGroupKeepsItsNumber(t *testing.T) {
	left := &groups{}
	raw, _ := json.Marshal(map[string]string{"command": "sleep 0.1 >/dev/null 2>&1 & echo $$ $!"})
	out, err := runBash(context.Background(), t.TempDir(), nil, left, raw)
	var group, child int
	if _, scanErr := fmt.Sscan(out, &group, &child); err != nil || scanErr != nil {
		t.Fatalf("%q, %v", out, err)
	}
	for i := 0; alive(fmt.Sprint(child)) && i < 100; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if syscall.Kill(-group, 0) != nil {
		t.Error("the number is free before the session ends")
	}
	_ = left.kill()
	// The system may take a moment to clear away the child, a member that has ended.
	for i := 0; syscall.Kill(-group, 0) == nil && i < 100; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if syscall.Kill(-group, 0) == nil {
		t.Error("the number is still held after the session")
	}
}

// Without a hold on its number, the group is killed while the number is still its own.
func TestGroupThatCannotBeHeldEndsAtOnce(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("needs bash")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	for _, quiet := range []string{" >/dev/null 2>&1", ""} { // without it, the output stays open
		if err := os.Symlink(bash, filepath.Join(bin, "bash")); err != nil {
			t.Fatal(err)
		}
		left := &groups{}
		raw, _ := json.Marshal(map[string]string{"command": "/bin/rm " + bin + "/bash; /bin/sleep 60" + quiet + " & echo $!"})
		out, err := runBash(context.Background(), t.TempDir(), nil, left, raw)
		pid, _, _ := strings.Cut(out, "\n")
		for i := 0; alive(pid) && i < 100; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		if err != nil || alive(pid) || len(left.kills) != 0 || !strings.Contains(out, "was stopped") {
			t.Errorf("%q, %v, alive %v, %d kept", out, err, alive(pid), len(left.kills))
		}
	}
}

func TestMCPServerThatCannotBeHeldIsRefused(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("needs bash")
	}
	s, dir := session(t, LLM{})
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

	s, dir := session(t, LLM{})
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

func alive(pid string) bool {
	state, err := os.ReadFile("/proc/" + pid + "/stat")
	return err == nil && !strings.Contains(string(state), ") Z ") && !strings.Contains(string(state), ") X ")
}

func TestHangingMCPServerEndsWithItsChildren(t *testing.T) {
	s, dir := session(t, LLM{})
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

func TestPipesDoNotHideFailures(t *testing.T) {
	for command, failed := range map[string]bool{
		"false | tail -5":                                    true,
		"(echo a; exit 3) 2>&1 |& cat":                       true,
		"set -eu; true && false | tee out":                   true,
		"echo x | tail nope":                                 true,
		"! true | tail":                                      true,
		"! false | tail":                                     true,  // "!" turns the status of tail
		"yes | head -1":                                      false, // stopped by head
		"true | tail":                                        false,
		"false | tail; echo ok":                              false,
		"false | tail || true":                               false,
		"grep nope /dev/null | wc -l":                        false,
		"cat <<E\nfalse | tail\nE":                           false,
		"echo 'a | tail \\'":                                 false,
		"exit 0; false | tail":                               false,
		"for i in 1; do echo a | tail; done":                 false,
		"! grep -q '| tail' /dev/null":                       false, // not a pipe
		"! grep -q \"| tail 'x'\" /dev/null":                 false,
		"if grep -q '| tail' /dev/null; then echo found; fi": false,
		"if false | tail | grep x | head; then :; fi":        false,
		"if ! false | tail; then echo a; fi":                 false,
		"! grep -q '| tail'\"'\" /dev/null":                  false,
		"# don't\nfalse | tail":                              true,
		"cat <<E\ndon't\nE\nfalse | tail":                    true,
		"echo \"it's\"; false | tail":                        true,
		"false | tee 'my out';\n":                            true,
	} {
		raw, _ := json.Marshal(map[string]string{"command": command})
		if out, err := runBash(context.Background(), t.TempDir(), nil, &groups{}, raw); (err != nil) != failed {
			t.Errorf("%s: %q, %v", command, out, err)
		}
	}
}

// The call a server ends in says so and is not repeated. The next one works, also
// after a server that ended between two calls.
func TestMCPServerIsStartedAgain(t *testing.T) {
	s, dir := session(t, LLM{})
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
	run := s.tools[len(s.tools)-1].Run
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
	s, dir := session(t, LLM{})
	if err := s.addMCP(context.Background(), dir, "", acp.McpServer{Http: &acp.McpServerHttpInline{Name: "m", Url: web.URL}}); err != nil {
		t.Fatal(err)
	}
	run := s.tools[len(s.tools)-1].Run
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
	s, dir := session(t, LLM{})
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
	s, dir := session(t, LLM{})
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
	s, dir := session(t, LLM{})
	env := []acp.EnvVariable{{Name: "AGENTH_SESSION", Value: "other"}}
	server := &acp.McpServerStdio{Name: "m", Command: "bash", Args: []string{"-c", "echo $AGENTH_SESSION > mark"}, Env: env}
	_ = s.addMCP(context.Background(), dir, "AGENTH_SESSION=mine", acp.McpServer{Stdio: server})
	if got, err := os.ReadFile(filepath.Join(dir, "mark")); string(got) != "mine\n" {
		t.Errorf("mark %q, %v", got, err)
	}
}

func TestWaits(t *testing.T) {
	for command, want := range map[string]bool{
		"sleep 5; cat log": true, "make\nsleep 0.5": true, "sleep $n": true, `python3 -c "import time; time.sleep(5)"`: true,
		"echo sleep": false, "cat sleep.go": false, "grep -r sleep .": false,
	} {
		raw, _ := json.Marshal(map[string]string{"command": command})
		if waits.Match(raw) != want {
			t.Errorf("%s: want %v", command, want)
		}
	}
}

func TestContentParts(t *testing.T) {
	var m message
	if err := json.Unmarshal([]byte(`{"content":["a",{"type":"thinking","thinking":[{"type":"text","text":"b"}]},{"type":"thinking","thinking":"c"},{"type":"text","text":"d"}]}`), &m); err != nil || *m.Content != "ad" || m.thinking != "bc" {
		t.Errorf("%v, %+v", err, m)
	}
}
