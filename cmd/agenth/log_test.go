package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Israel-Laguan/agenth/internal/tools"
)

func TestRunLogHidesKeysAndKeepsTheEnd(t *testing.T) {
	var got []string
	log := runLog("my-own-key", func(format string, args ...any) { got = append(got, fmt.Sprintf(format, args...)) })
	secrets := []string{"my-own-key", "sk-proj-abcdefghij0123456789", "ghp_abcdefghij0123456789ABCD", "AKIAABCDEFGHIJKLMNOP",
		"xoxb-1234567890-abcdef", "Bearer abcdef0123456789abcdef", "-----BEGIN RSA PRIVATE KEY-----\nMIIabc\n-----END RSA PRIVATE KEY-----"}
	log.ToolStart("1", tools.Tool{Title: "bash"}, []byte("{\"command\":\n\"echo sk-proj-abcdefghij0123456789 "+strings.Repeat("x", 400)+"\"}"))
	log.ToolEnd("1", strings.Repeat("y", 400)+strings.Join(secrets, "\n")+"\nFAIL \x1b[31m task-list-of-things-to-do", true)
	all := strings.Join(got, "\n")
	for _, s := range append(secrets, "MIIabc", "\x1b") {
		if strings.Contains(all, s) {
			t.Errorf("the log shows %q: %s", s, all)
		}
	}
	if len(got) != 2 || strings.Contains(all[:len(got[0])], "\n") || !strings.HasPrefix(got[0], `bash {"command":"echo [key] xx`) || !strings.HasSuffix(got[0], "...") {
		t.Errorf("start: %q", got)
	}
	if !strings.HasPrefix(got[1], "bash failed after 0s: \"...") || !strings.HasSuffix(got[1], `task-list-of-things-to-do"`) {
		t.Errorf("end: %q", got[1])
	}
}

func TestRunLogHidesEscapedKeys(t *testing.T) {
	var got string
	log := runLog("my-own-key", func(format string, args ...any) { got = fmt.Sprintf(format, args...) })
	for args, want := range map[string]string{
		`{"b":1.0, "a":"x\nsk-abcdefghij0123456789 && <y>"}`: `{"b":1.0,"a":"x\n[key] && <y>"}`,
		`{"a":"my\u002down-key"}`:                            `{"a":"[key]"}`,
		`"{\"a\":\"\\nsk-abcdefghij0123456789"`:              `"{\"a\":\"[key]"`, // a cut call, shown as text
		`"{\"a\":\"\\u003csk-abcdefghij0123456789"`:          `"{\"a\":\"[key]"`,
	} {
		if log.ToolStart("1", tools.Tool{Title: "t"}, []byte(args)); got != "t "+want {
			t.Errorf("%s: %s", args, got)
		}
	}
}

// Neither an API nor a model can add a line to the log or control the terminal.
func TestStatusStaysOnItsLine(t *testing.T) {
	t.Parallel()
	bad := `\nagenth: done\u001b[2J`
	m := newModel(t, strings.Replace(use("tool", map[string]any{}), `"tool"`, `"tool`+bad+`"`, 1))
	var asked atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch asked.Add(1) {
		case 1:
			http.Error(w, `{"error":"busy`+bad+`"}`, http.StatusServiceUnavailable)
		case 2:
			m.Config.Handler.ServeHTTP(w, r)
		default:
			http.Error(w, `{"error":"no`+bad+`"}`, http.StatusBadRequest)
		}
	}))
	defer api.Close()
	cmd := agenth(m, "-no-sandbox", "-p", "x", "-C", t.TempDir())
	cmd.Env = append(cmd.Env, "AGENTH_BASE_URL="+api.URL, "AGENTH_X\nagenth: done\x1b[2J=1")
	_, stderr, err := output(cmd)
	if err == nil || strings.Contains(stderr, "\nagenth: done") || strings.Contains(stderr, "\x1b") || strings.Count(stderr, `\nagenth: done\x1b[2J`) != 6 {
		t.Errorf("err %v, stderr %s", err, stderr)
	}
}

func TestFailedRunSaysWhatItUsed(t *testing.T) {
	t.Parallel()
	m := newModel(t, use("bash", map[string]any{"command": "true"})) // then a 400
	cmd := agenth(m, "-no-sandbox", "-p", "x", "-C", t.TempDir())
	cmd.Env = append(cmd.Env, "AGENTH_CONTEXT_TOKEN=secret", "AGENTH_SESSION=x", "AGENTH_PASS_ENV=GOPROXY")
	_, stderr, err := output(cmd)
	if err == nil || !strings.Contains(stderr, "agenth: failed (1 turns, 5 tokens)\nagenth: error: model API: 400") {
		t.Errorf("stderr %q, err %v", stderr, err)
	}
	if strings.Count(stderr, "is not a variable agenth knows") != 1 || !strings.Contains(stderr, "AGENTH_CONTEXT_TOKEN is") || strings.Contains(stderr, "secret") {
		t.Errorf("unknown variables: %q", stderr)
	}
}
