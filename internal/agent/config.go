package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	DefaultBaseURL       = "https://api.openai.com/v1"
	DefaultContextTokens = 100_000
)

// configPath is where the profiles are. The file may hold API keys.
func configPath() (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".agenth", "config.json"), err
}

// LoadProfile reads one model setup from ~/.agenth/config.json.
func LoadProfile(name string) (LLM, error) {
	path, err := configPath()
	if err != nil {
		return LLM{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return LLM{}, err
	}
	var cfg struct {
		Profiles map[string]struct {
			BaseURL       string `json:"base_url"`
			Model         string `json:"model"`
			APIKey        string `json:"api_key"`
			ContextTokens int    `json:"context_tokens"`
		} `json:"profiles"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields() // a misspelled base_url would send the key to the default API
	if err := dec.Decode(&cfg); err != nil {
		return LLM{}, fmt.Errorf("%s: %w", path, err)
	}
	p, ok := cfg.Profiles[name]
	if !ok {
		return LLM{}, fmt.Errorf("%s has no profile %q, only: %s", path, name, strings.Join(slices.Sorted(maps.Keys(cfg.Profiles)), ", "))
	}
	if p.APIKey != "" && p.BaseURL == "" {
		return LLM{}, fmt.Errorf("%s: profile %q has an api_key but no base_url to send it to", path, name)
	}
	if p.ContextTokens < 0 {
		return LLM{}, fmt.Errorf("%s: profile %q: context_tokens must be a positive number", path, name)
	}
	return LLM{BaseURL: p.BaseURL, APIKey: p.APIKey, Model: p.Model, ContextTokens: p.ContextTokens}, nil
}
