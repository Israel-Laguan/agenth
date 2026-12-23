package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// LLM calls an OpenAI-compatible chat completions endpoint.
type LLM struct {
	BaseURL string
	APIKey  string
	Model   string
	// ContextTokens is roughly how much history to send; 0 means no limit.
	ContextTokens int
	// Params are more fields for the request body.
	Params map[string]json.RawMessage
}

type message struct {
	Role       string     `json:"role"`
	Content    *string    `json:"content"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	// Thinking goes back as it came: some APIs refuse a tool's result without it.
	Reasoning        *string          `json:"reasoning,omitempty"`
	ReasoningContent *string          `json:"reasoning_content,omitempty"`
	ReasoningDetails *json.RawMessage `json:"reasoning_details,omitempty"`

	parts json.RawMessage // content that came as a list, such as Mistral's thinking and text
}

type plainMessage message // without the methods below

func (m *message) UnmarshalJSON(data []byte) error {
	in := struct {
		*plainMessage
		Content json.RawMessage `json:"content"`
	}{plainMessage: (*plainMessage)(m)}
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	if !bytes.HasPrefix(in.Content, []byte("[")) {
		if len(in.Content) == 0 {
			return nil
		}
		return json.Unmarshal(in.Content, &m.Content)
	}
	var parts []struct{ Type, Text string }
	if err := json.Unmarshal(in.Content, &parts); err != nil {
		return err
	}
	text := ""
	for _, p := range parts {
		if p.Type == "text" {
			text += p.Text
		}
	}
	m.Content, m.parts = &text, in.Content
	return nil
}

// MarshalJSON sends a list back as it came.
func (m message) MarshalJSON() ([]byte, error) {
	if m.parts == nil {
		return json.Marshal(plainMessage(m))
	}
	return json.Marshal(struct {
		plainMessage
		Content json.RawMessage `json:"content"`
	}{plainMessage(m), m.parts})
}

type toolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
	ExtraContent *json.RawMessage `json:"extra_content,omitempty"` // Gemini's thought signature
}

type choice struct {
	Message            message         `json:"message"`
	FinishReason       string          `json:"finish_reason"`
	NativeFinishReason string          `json:"native_finish_reason"` // OpenRouter's, from the provider
	Error              json.RawMessage `json:"error"`                // OpenRouter's, with the finish reason "error"
}

// cut reports whether the API says it cut the reply. Mistral says
// "model_length" when the context is full.
func (c choice) cut() bool {
	return c.FinishReason == "length" || c.FinishReason == "model_length" || c.NativeFinishReason == "length"
}

type completion struct {
	Choices []choice `json:"choices"`
	Usage   struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
}

const (
	llmAttempts = 4
	// Waits double from retryDelay, so these cover limits that reset each minute.
	rateLimitAttempts = 7
	// A longer Retry-After is a spent quota rather than a burst: fail at once.
	maxRetryAfter = 5 * time.Minute
)

var (
	llmClient  = &http.Client{Timeout: 10 * time.Minute}
	retryDelay = time.Second
)

func (l LLM) complete(ctx context.Context, messages []message, tools []Tool) (completion, error) {
	req := map[string]any{"model": l.Model, "messages": messages}
	for k, v := range l.Params {
		req[k] = v
	}
	if len(tools) > 0 {
		req["tools"] = toolDefs(tools)
	}
	body, err := json.Marshal(req)
	if err != nil {
		return completion{}, err
	}
	for attempt := 1; ; attempt++ {
		out, attempts, wait, err := l.post(ctx, body)
		if err == nil || attempt >= attempts || ctx.Err() != nil {
			return out, err
		}
		if wait > maxRetryAfter {
			return out, fmt.Errorf("%w (retry after %s)", err, wait.Round(time.Second))
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(max(wait, retryDelay<<(attempt-1))):
		}
	}
}

// cut reports whether a reply with tool calls was cut at its token limit. Some
// APIs then still say "tool_calls", and even close the JSON of half a call.
func (l LLM) cut(out completion) bool {
	if out.Choices[0].cut() {
		return true
	}
	for _, name := range []string{"max_tokens", "max_completion_tokens"} {
		var limit float64
		if json.Unmarshal(l.Params[name], &limit) == nil && limit > 0 && float64(out.Usage.CompletionTokens) >= limit {
			return true
		}
	}
	return false
}

func toolDefs(tools []Tool) []any {
	defs := make([]any, len(tools))
	for i, t := range tools {
		defs[i] = map[string]any{"type": "function", "function": map[string]any{
			"name": t.Name, "description": t.Description, "parameters": t.Schema,
		}}
	}
	return defs
}

// retryAfter reads a Retry-After header, in seconds or as a date; 0 if there is none.
func retryAfter(h http.Header) time.Duration {
	v := h.Get("Retry-After")
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(n) * time.Second
	}
	if at, err := http.ParseTime(v); err == nil {
		return time.Until(at)
	}
	return 0
}

// post sends one request. After a failure, attempts is how many tries in all
// that kind of failure is worth, and wait is how long the API asked us to wait.
func (l LLM) post(ctx context.Context, body []byte) (out completion, attempts int, wait time.Duration, err error) {
	url := strings.TrimRight(l.BaseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return out, 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if l.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+l.APIKey)
	}
	resp, err := llmClient.Do(req)
	if err != nil {
		return out, llmAttempts, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return out, llmAttempts, 0, err
	}
	if resp.StatusCode != http.StatusOK {
		switch {
		case resp.StatusCode == http.StatusTooManyRequests:
			attempts = rateLimitAttempts
		case resp.StatusCode >= 500:
			attempts = llmAttempts
		}
		return out, attempts, retryAfter(resp.Header), fmt.Errorf("model API: %s: %s", resp.Status, bytes.TrimSpace(data[:min(len(data), 500)]))
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, 0, 0, fmt.Errorf("model API: decode response: %w", err)
	}
	if len(out.Choices) == 0 {
		return out, 0, 0, fmt.Errorf("model API: response has no choices")
	}
	if c := out.Choices[0]; c.FinishReason == "error" {
		return out, llmAttempts, 0, fmt.Errorf("model API: the reply broke off with an error: %s", c.Error[:min(len(c.Error), 500)])
	}
	return out, 0, 0, nil
}
