package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestModelCanDropTheRunBudget(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.Mkdir(filepath.Join(home, ".agenth"), 0o700); err != nil {
		t.Fatal(err)
	}
	config := `{"profiles":{"p":{"run_tokens":1000,"run_seconds":1000,"models":{
		"free":{"run_tokens":0,"run_seconds":0},"same":{},"less":{"run_tokens":5,"run_seconds":5}}},
		"bad":{"run_seconds":-1}}}`
	if err := os.WriteFile(filepath.Join(home, ".agenth", "config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	for model, want := range map[string]int{"": 1000, "free": 0, "same": 1000, "less": 5} {
		if llm, _, err := loadProfile("p", model); err != nil || llm.RunTokens != want || llm.RunTime != time.Duration(want)*time.Second {
			t.Errorf("%q: %d, %s, %v; want %d", model, llm.RunTokens, llm.RunTime, err, want)
		}
	}
	if _, _, err := loadProfile("bad", ""); err == nil || !strings.Contains(err.Error(), "run_seconds must be") {
		t.Errorf("negative time: %v", err)
	}
}
