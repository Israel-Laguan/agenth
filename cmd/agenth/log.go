package main

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/Israel-Laguan/agenth/internal/agent"
	"github.com/Israel-Laguan/agenth/internal/tools"
)

// maxLogged is how many bytes of a call and of its result the log shows.
const maxLogged = 300

// keys matches the known formats of API keys and tokens, also right behind a
// JSON escape, as in the text of a JSON file.
var keys = regexp.MustCompile(`(\b|\\([bfnrt]|u[0-9a-fA-F]{4}))((sk|pk|rk)[-_][\w-]{16,}|gh[a-z]_\w{20,}|github_pat_\w{20,}|glpat-[\w-]{16,}|` +
	`xox[a-z]-[\w-]{10,}|(AKIA|ASIA)[A-Z0-9]{16}\b|AIza[\w-]{30,}|eyJ[\w-]{8,}\.[\w-]{8,}\.[\w-]*|` +
	`(?i:bearer\s+)[\w.~+/-]{16,})|-----BEGIN [A-Z ]*PRIVATE KEY-----(?s:.*?)(-----END [A-Z ]*PRIVATE KEY-----|$)`)

var jsonString = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

// hideInJSON hides keys in the strings of valid JSON as they are once decoded,
// as an escape could hide a key from hide.
func hideInJSON(args []byte, hide func(string) string) string {
	var line bytes.Buffer
	_ = json.Compact(&line, args)
	return jsonString.ReplaceAllStringFunc(line.String(), func(quoted string) string {
		var text string
		_ = json.Unmarshal([]byte(quoted), &text)
		var out strings.Builder
		enc := json.NewEncoder(&out)
		enc.SetEscapeHTML(false) // to keep commands readable
		_ = enc.Encode(hide(text))
		return strings.TrimSpace(out.String())
	})
}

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
		ToolStart: func(_ string, t tools.Tool, args json.RawMessage) {
			started, name = time.Now(), hide(t.Title)
			text := hideInJSON(args, hide)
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
