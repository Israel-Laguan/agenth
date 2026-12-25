package cmd

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Israel-Laguan/agenth/internal/llm"
)

// What a profile or the environment leaves out.
const (
	defaultBaseURL       = "https://api.openai.com/v1"
	defaultContextTokens = 100_000
)

// configPath is where the profiles are. The file may hold API keys.
func configPath() (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".agenth", "config.json"), err
}

// settings can be given for a whole profile, and again for one of its models.
type settings struct {
	Model         string                     `json:"model"`
	ContextTokens int                        `json:"context_tokens"`
	RunTokens     *int                       `json:"run_tokens"`  // 0 is no limit, also where the profile has one
	RunSeconds    *int                       `json:"run_seconds"` // as run_tokens
	Params        map[string]json.RawMessage `json:"params"`      // copied into the request body
}

// ownFields are the request fields agenth sets or depends on.
var ownFields = []string{"model", "messages", "tools", "stream", "n"}

// runTime caps the seconds, as a huge number would overflow and mean no limit.
func runTime(seconds int) time.Duration {
	return time.Duration(min(seconds, math.MaxInt32)) * time.Second
}

func (s settings) check() error {
	if s.ContextTokens < 0 {
		return errors.New("context_tokens must be a positive number")
	}
	if s.RunTokens != nil && *s.RunTokens < 0 {
		return errors.New("run_tokens must be a positive number")
	}
	if s.RunSeconds != nil && *s.RunSeconds < 0 {
		return errors.New("run_seconds must be a positive number")
	}
	for _, f := range ownFields {
		if _, ok := s.Params[f]; ok {
			return fmt.Errorf("params cannot set %q, agenth does", f)
		}
	}
	return nil
}

// loadProfile reads one model setup from ~/.agenth/config.json. model, if set,
// replaces the profile's own: a name under its "models", or any the API knows.
// The note, if any, is for the user.
func loadProfile(name, model string) (client llm.Client, note string, err error) {
	path, err := configPath()
	if err != nil {
		return llm.Client{}, "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return llm.Client{}, "", err
	}
	var cfg struct {
		Profiles map[string]struct {
			BaseURL string `json:"base_url"`
			APIKey  string `json:"api_key"`
			settings
			Models map[string]settings `json:"models"`
		} `json:"profiles"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields() // a misspelled base_url would send the key to the default API
	if err := dec.Decode(&cfg); err != nil {
		return llm.Client{}, "", fmt.Errorf("%s: %w", path, err)
	}
	p, ok := cfg.Profiles[name]
	if !ok {
		return llm.Client{}, "", fmt.Errorf("%s has no profile %q, only: %s", path, name, strings.Join(slices.Sorted(maps.Keys(cfg.Profiles)), ", "))
	}
	if p.APIKey != "" && p.BaseURL == "" {
		return llm.Client{}, "", fmt.Errorf("%s: profile %q has an api_key but no base_url to send it to", path, name)
	}
	if err := p.check(); err != nil {
		return llm.Client{}, "", fmt.Errorf("%s: profile %q: %w", path, name, err)
	}
	for key, m := range p.Models {
		if err := m.check(); err != nil {
			return llm.Client{}, "", fmt.Errorf("%s: profile %q: model %q: %w", path, name, key, err)
		}
	}
	use := p.settings
	use.Model = cmp.Or(model, p.Model)
	if m, ok := p.Models[use.Model]; ok {
		use.Model = cmp.Or(m.Model, use.Model)
		use.ContextTokens = cmp.Or(m.ContextTokens, use.ContextTokens)
		if m.RunTokens != nil {
			use.RunTokens = m.RunTokens
		}
		if m.RunSeconds != nil {
			use.RunSeconds = m.RunSeconds
		}
		if m.Params != nil {
			use.Params = m.Params // replaces, never merges
		}
	} else if len(p.Models) > 0 && use.Model != p.Model {
		note = fmt.Sprintf("profile %q does not list model %q, so it gets the profile's own settings", name, use.Model)
	}
	client = llm.Client{BaseURL: p.BaseURL, APIKey: p.APIKey, Model: use.Model, ContextTokens: use.ContextTokens, Params: use.Params}
	if use.RunTokens != nil {
		client.RunTokens = *use.RunTokens
	}
	if use.RunSeconds != nil {
		client.RunTime = runTime(*use.RunSeconds)
	}
	return client, note, nil
}
