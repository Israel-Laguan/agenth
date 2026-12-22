package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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
}

type message struct {
	Role       string     `json:"role"`
	Content    *string    `json:"content"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type toolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type completion struct {
	Choices []struct {
		Message      message `json:"message"`
		FinishReason string  `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		TotalTokens int `json:"total_tokens"`
	} `json:"usage"`
}

const llmAttempts = 4

var (
	llmClient  = &http.Client{Timeout: 10 * time.Minute}
	retryDelay = time.Second
)

func (l LLM) complete(ctx context.Context, messages []message, tools []Tool) (completion, error) {
	req := map[string]any{"model": l.Model, "messages": messages}
	if len(tools) > 0 {
		req["tools"] = toolDefs(tools)
	}
	body, err := json.Marshal(req)
	if err != nil {
		return completion{}, err
	}
	for attempt := 1; ; attempt++ {
		out, retry, err := l.post(ctx, body)
		if err == nil || !retry || attempt == llmAttempts || ctx.Err() != nil {
			return out, err
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(retryDelay << (attempt - 1)):
		}
	}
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

// post sends one request; retry reports whether the failure may be temporary.
func (l LLM) post(ctx context.Context, body []byte) (out completion, retry bool, err error) {
	url := strings.TrimRight(l.BaseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return out, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if l.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+l.APIKey)
	}
	resp, err := llmClient.Do(req)
	if err != nil {
		return out, true, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return out, true, err
	}
	if resp.StatusCode != http.StatusOK {
		retry = resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return out, retry, fmt.Errorf("model API: %s: %s", resp.Status, bytes.TrimSpace(data[:min(len(data), 500)]))
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, false, fmt.Errorf("model API: decode response: %w", err)
	}
	if len(out.Choices) == 0 {
		return out, false, fmt.Errorf("model API: response has no choices")
	}
	return out, false, nil
}
