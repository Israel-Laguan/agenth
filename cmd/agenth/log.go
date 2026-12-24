package main

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"agenth/internal/agent"
)

// maxLogged is how many bytes of a call and of its result the log shows.
const maxLogged = 300

// keys matches the known formats of API keys and tokens.
var keys = regexp.MustCompile(`\b(sk|pk|rk)[-_][\w-]{16,}|\bgh[a-z]_\w{20,}|\bgithub_pat_\w{20,}|\bglpat-[\w-]{16,}|` +
	`\bxox[a-z]-[\w-]{10,}|\b(AKIA|ASIA)[A-Z0-9]{16}\b|\bAIza[\w-]{30,}|\beyJ[\w-]{8,}\.[\w-]{8,}\.[\w-]*|` +
	`(?i:\bbearer\s+)[\w.~+/-]{16,}|-----BEGIN [A-Z ]*PRIVATE KEY-----(?s:.*?)(-----END [A-Z ]*PRIVATE KEY-----|$)`)

// runLog reports each model call and each tool, with keys hidden. A long result
// shows its end, where a command says what went wrong.
func runLog(apiKey string, logf func(string, ...any)) agent.Observer {
	hide := func(text string) string {
		if apiKey != "" {
			text = strings.ReplaceAll(text, apiKey, "[key]")
		}
		return keys.ReplaceAllString(text, "[key]")
	}
	var started time.Time // calls run one at a time
	var name string
	return agent.Observer{
		Retry: func(text string) { logf("%s", hide(text)) },
		Asked: func(took time.Duration, in, out int) {
			logf("model: %s, %d tokens in, %d out", took.Round(100*time.Millisecond), in, out)
		},
		ToolStart: func(_ string, t agent.Tool, args json.RawMessage) {
			started, name = time.Now(), t.Title
			var line bytes.Buffer
			_ = json.Compact(&line, args) // it was valid, and may have had line breaks
			text := hide(line.String())
			if len(text) > maxLogged {
				text = strings.ToValidUTF8(text[:maxLogged], "") + "..."
			}
			logf("%s %s", name, text)
		},
		ToolEnd: func(_, output string, failed bool) {
			state := "ok"
			if failed {
				state = "failed"
			}
			text := strings.TrimSpace(hide(output))
			if len(text) > maxLogged {
				text = "..." + strings.ToValidUTF8(text[len(text)-maxLogged:], "")
			}
			// Quoted, so that output cannot fake a line or control the terminal.
			logf("%s %s after %s: %q", name, state, time.Since(started).Round(100*time.Millisecond), text)
		},
	}
}
