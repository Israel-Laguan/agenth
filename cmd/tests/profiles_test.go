package tests

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeProfiles(t *testing.T, home, config string) {
	t.Helper()
	_ = os.MkdirAll(filepath.Join(home, ".agenth"), 0o700)
	if err := os.WriteFile(filepath.Join(home, ".agenth", "config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestProfiles(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	m := newModel(t, say("ok"), say("ok"))
	run := func(args ...string) (string, error) {
		cmd := agenth(m, append(args, "-no-sandbox", "-p", "x", "-C", t.TempDir())...)
		// The profile's key must not go to a URL from the environment, nor the reverse.
		cmd.Env = append(cmd.Env, "HOME="+home, "AGENTH_BASE_URL=http://127.0.0.1:1", "AGENTH_API_KEY=env-key", "AGENTH_MODEL=env-model", "AGENTH_CONTEXT_TOKENS=bad")
		_, stderr, err := output(cmd)
		return stderr, err
	}
	if stderr, err := run("-profile", "strong"); err == nil || !strings.Contains(stderr, "config.json: no such file") {
		t.Errorf("no file: stderr %q, err %v", stderr, err)
	}
	writeProfiles(t, home, fmt.Sprintf(`{"profiles": {
		"strong": {"base_url": %q, "model": "big", "api_key": "test-key", "context_tokens": 5000},
		"no-model": {"base_url": %q, "api_key": "test-key"},
		"no-url": {"model": "big", "api_key": "test-key"},
		"negative": {"model": "big", "context_tokens": -1}}}`, m.URL, m.URL))
	for _, c := range []struct{ profile, override, model string }{{"strong", "", "big"}, {"no-model", "other", "other"}} {
		stderr, err := run("-profile", c.profile, "-model", c.override)
		if err != nil || !strings.Contains(m.last(), `"model":"`+c.model+`"`) {
			t.Errorf("%v: stderr %q, err %v", c, stderr, err)
		}
	}
	for profile, want := range map[string]string{"no-model": "no model", "no-url": "no base_url", "negative": "positive number", "nope": "only: negative, no-model, no-url, strong", "": "has no profile"} {
		if stderr, err := run("-profile", profile); err == nil || !strings.Contains(stderr, want) {
			t.Errorf("profile %q: stderr %q, err %v; want %q", profile, stderr, err, want)
		}
	}
	writeProfiles(t, home, `{"profiles": {"strong": {"baseurl": "http://x", "model": "big", "api_key": "secret-key"}}}`)
	if stderr, err := run("-profile", "strong"); err == nil || !strings.Contains(stderr, "baseurl") || strings.Contains(stderr, "secret-key") {
		t.Errorf("misspelled field: stderr %q, err %v", stderr, err)
	}
	if m.count() != 2 {
		t.Errorf("%d requests, want 2", m.count())
	}
}

func TestModelSettings(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	m := newModel(t)
	run := func(profile, model string) (string, error) {
		m.mu.Lock()
		m.replies = []string{say("ok")}
		m.mu.Unlock()
		cmd := agenth(m, "-profile", profile, "-model", model, "-no-sandbox", "-p", "x", "-C", t.TempDir())
		cmd.Env = append(cmd.Env, "HOME="+home)
		_, stderr, err := output(cmd)
		return stderr, err
	}
	bad := ""
	for _, f := range []string{"model", "messages", "tools", "stream", "n"} {
		bad += fmt.Sprintf(`, "bad-%s": {"model": "m", "models": {"other": {"params": {%q: 1}}}}`, f, f)
	}
	writeProfiles(t, home, fmt.Sprintf(`{"profiles": {"p": {
		"base_url": %q, "api_key": "test-key", "model": "org/big:free",
		"params": {"max_tokens": 900, "top_p": 0.5},
		"models": {
			"listed": {"params": {"reasoning": {"effort": "low"}}},
			"quick": {"model": "org/big:free", "params": {"reasoning": {"enabled": false}}},
			"plain": {"params": {}},
			"size-only": {"context_tokens": 5000}}},
		"bad-size": {"model": "m", "models": {"other": {"context_tokens": -1}}}%s}}`, m.URL, bad))
	const own = `"max_tokens":900`
	for _, c := range []struct {
		name, model, params string
		note                bool
	}{
		{"", "org/big:free", own, false},
		{"listed", "listed", `"reasoning":{"effort":"low"}`, false},
		{"quick", "org/big:free", `"reasoning":{"enabled":false}`, false},
		{"plain", "plain", "", false},
		{"size-only", "size-only", own, false},
		{"unlisted", "unlisted", own, true},
	} {
		stderr, err := run("p", c.name)
		if err != nil {
			t.Fatalf("%q: %v, stderr %q", c.name, err, stderr)
		}
		req := m.last()
		if !strings.Contains(req, `"model":"`+c.model+`"`) || !strings.Contains(req, c.params) || !strings.Contains(stderr, c.params) {
			t.Errorf("%q: stderr %q, request %s", c.name, stderr, req)
		}
		if strings.Contains(req, own) != (c.params == own) { // replaced, not merged
			t.Errorf("%q: wrong use of the profile's params: %s", c.name, req)
		}
		if strings.Contains(stderr, "does not list") != c.note {
			t.Errorf("%q: stderr %q, want a note: %v", c.name, stderr, c.note)
		}
	}
	sent := m.count()
	for _, f := range []string{"model", "messages", "tools", "stream", "n"} {
		if stderr, err := run("bad-"+f, ""); err == nil || !strings.Contains(stderr, `params cannot set "`+f+`"`) {
			t.Errorf("%s in params: stderr %q, err %v", f, stderr, err)
		}
	}
	if stderr, err := run("bad-size", ""); err == nil || !strings.Contains(stderr, "positive number") {
		t.Errorf("bad size: stderr %q, err %v", stderr, err)
	}
	writeProfiles(t, home, `{"profiles": {"p": {"model": "m", "models": {"m": {"parms": {}}}}}}`)
	if stderr, err := run("p", ""); err == nil || !strings.Contains(stderr, "parms") {
		t.Errorf("misspelled field: stderr %q, err %v", stderr, err)
	}
	if m.count() != sent {
		t.Error("a request was sent with a bad config")
	}
}
