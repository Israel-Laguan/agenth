package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestModelCanDropTheRunBudget(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.Mkdir(filepath.Join(home, ".agenth"), 0o700); err != nil {
		t.Fatal(err)
	}
	config := `{"profiles":{"p":{"run_tokens":1000,"models":{"free":{"run_tokens":0},"same":{},"less":{"run_tokens":5}}}}}`
	if err := os.WriteFile(filepath.Join(home, ".agenth", "config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	for model, want := range map[string]int{"": 1000, "free": 0, "same": 1000, "less": 5} {
		if llm, _, err := LoadProfile("p", model); err != nil || llm.RunTokens != want {
			t.Errorf("%q: %d, %v; want %d", model, llm.RunTokens, err, want)
		}
	}
}
