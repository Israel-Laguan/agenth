package cmd

import (
	"fmt"
	"strings"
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
