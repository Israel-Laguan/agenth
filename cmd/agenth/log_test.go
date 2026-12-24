package main

import (
	"fmt"
	"strings"
	"testing"

	"agenth/internal/agent"
)

func TestRunLogHidesKeysAndKeepsTheEnd(t *testing.T) {
	var got []string
	log := runLog("my-own-key", func(format string, args ...any) { got = append(got, fmt.Sprintf(format, args...)) })
	secrets := []string{"my-own-key", "sk-proj-abcdefghij0123456789", "ghp_abcdefghij0123456789ABCD", "AKIAABCDEFGHIJKLMNOP",
		"xoxb-1234567890-abcdef", "Bearer abcdef0123456789abcdef", "-----BEGIN RSA PRIVATE KEY-----\nMIIabc\n-----END RSA PRIVATE KEY-----"}
	log.ToolStart("1", agent.Tool{Title: "bash"}, []byte("{\"command\":\n\"echo sk-proj-abcdefghij0123456789 "+strings.Repeat("x", 400)+"\"}"))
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
