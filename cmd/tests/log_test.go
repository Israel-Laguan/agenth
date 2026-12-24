package tests

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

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
