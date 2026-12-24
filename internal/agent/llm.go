package agent

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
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
	// RunTokens stops a run that has used this many; 0 means no limit.
	RunTokens int
	// Params are more fields for the request body.
	Params map[string]json.RawMessage

	retry func(string) // hears why a request is made again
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

	parts    json.RawMessage // content that came as a list, such as Mistral's thinking and text
	thinking string          // from parts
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
	var parts []part
	if err := json.Unmarshal(in.Content, &parts); err != nil {
		return err
	}
	text := ""
	for _, p := range parts {
		if p.Type == "text" {
			text += p.Text
		}
		var inner []part // Mistral's; Anthropic has a string
		if json.Unmarshal(p.Thinking, &inner) != nil {
			var s string
			_ = json.Unmarshal(p.Thinking, &s)
			m.thinking += s
		}
		for _, t := range inner {
			m.thinking += t.Text
		}
	}
	m.Content, m.parts = &text, in.Content
	return nil
}

// part is a piece of a content list. A plain string is text.
type part struct {
	Type, Text string
	Thinking   json.RawMessage
}

func (p *part) UnmarshalJSON(data []byte) error {
	if bytes.HasPrefix(data, []byte(`"`)) {
		p.Type = "text"
		return json.Unmarshal(data, &p.Text)
	}
	type plain part
	return json.Unmarshal(data, (*plain)(p))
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
		Name      string    `json:"name"`
		Arguments arguments `json:"arguments"`
	} `json:"function"`
	ExtraContent *json.RawMessage `json:"extra_content,omitempty"` // Gemini's thought signature
}

// arguments is JSON in a string. Some APIs send the object itself.
type arguments string

func (a *arguments) UnmarshalJSON(data []byte) error {
	if bytes.HasPrefix(data, []byte("{")) {
		*a = arguments(data)
		return nil
	}
	return json.Unmarshal(data, (*string)(a))
}

type choice struct {
	Message            message         `json:"message"`
	FinishReason       string          `json:"finish_reason"`
	NativeFinishReason string          `json:"native_finish_reason"` // OpenRouter's, from the provider
	Error              json.RawMessage `json:"error"`                // OpenRouter's, when the provider failed midway
}

// cut reports whether the API says it cut the reply. Mistral says
// "model_length" when the context is full.
func (c choice) cut() bool {
	return c.FinishReason == "length" || c.FinishReason == "model_length" || c.NativeFinishReason == "length"
}

type usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

type completion struct {
	Choices []choice `json:"choices"`
	Usage   usage    `json:"usage"`
	failed  usage    // of the tries before this one
}

// errTooLong means the history does not fit the model's context.
var errTooLong = errors.New("the history is too long for the model")

// tooLong matches how OpenAI, Mistral, Anthropic, llama.cpp and others say that.
var tooLong = regexp.MustCompile(`(?i)context.?(length|window|size)|(prompt|input|request) is too (long|large)|too large for model`)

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
	var failed usage
	tries := map[int]int{} // by limit, so a wait for a rate limit does not use up the tries of a broken reply
	for {
		out, attempts, wait, err := l.post(ctx, body)
		out.failed = failed
		tries[attempts]++
		if err == nil || tries[attempts] >= attempts || ctx.Err() != nil {
			return out, err
		}
		if wait > maxRetryAfter {
			return out, fmt.Errorf("%w (retry after %s)", err, wait.Round(time.Second))
		}
		failed.PromptTokens += out.Usage.PromptTokens
		failed.CompletionTokens += out.Usage.CompletionTokens
		failed.TotalTokens += out.Usage.TotalTokens
		if l.RunTokens > 0 && failed.TotalTokens >= l.RunTokens {
			return completion{failed: failed}, ErrRunTokens
		}
		wait = max(wait, retryDelay<<(tries[attempts]-1))
		if l.retry != nil {
			reason := err.Error()
			l.retry(fmt.Sprintf("%s; trying again in %s", reason[:min(len(reason), 200)], wait.Round(time.Second)))
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(wait):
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

// apiMessage is what an API's error says, without the rest of the body, which
// can hold account details. A body that is not JSON is shown as it is.
func apiMessage(body []byte) string {
	text := strings.TrimSpace(string(body))
	if len(body) == 0 || json.Valid(body) {
		text = cmp.Or(errorText(body), "the API gave no reason")
	}
	return strings.ToValidUTF8(text[:min(len(text), 500)], "")
}

func errorText(body json.RawMessage) string {
	var text string
	if len(body) == 0 || json.Unmarshal(body, &text) == nil {
		return text
	}
	var e struct {
		Error, Message, Detail, Code json.RawMessage
		Metadata                     struct{ Raw string } // OpenRouter's: what the provider said
	}
	_ = json.Unmarshal(body, &e) // a field of another shape stays empty
	if text = errorText(e.Error); text != "" {
		return text
	}
	for _, field := range []json.RawMessage{e.Message, e.Detail} {
		if text == "" && json.Unmarshal(field, &text) != nil {
			text = string(field) // such as Mistral's list of refused fields
		}
	}
	if e.Metadata.Raw != "" {
		text += ": " + apiMessage([]byte(e.Metadata.Raw))
	}
	if _, err := strconv.Atoi(string(e.Code)); err == nil && text != "" {
		text = string(e.Code) + ": " + text
	}
	return text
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
	reason := apiMessage(data)
	if resp.StatusCode != http.StatusOK {
		switch {
		case resp.StatusCode == http.StatusTooManyRequests:
			attempts = rateLimitAttempts
		case resp.StatusCode >= 500, resp.StatusCode == http.StatusRequestTimeout:
			attempts = llmAttempts
		}
		err := fmt.Errorf("model API: %s: %s", resp.Status, strings.TrimPrefix(reason, strconv.Itoa(resp.StatusCode)+": "))
		if resp.StatusCode == http.StatusRequestEntityTooLarge || resp.StatusCode == http.StatusBadRequest && tooLong.Match(data) {
			err = fmt.Errorf("%w: %w", errTooLong, err)
		}
		return out, attempts, retryAfter(resp.Header), err
	}
	if !json.Valid(data) { // such as a proxy's error page, or nothing
		return out, llmAttempts, 0, fmt.Errorf("model API: the response is not JSON: %q", reason)
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, 0, 0, fmt.Errorf("model API: decode response: %w", err)
	}
	if len(out.Choices) == 0 {
		return out, llmAttempts, 0, fmt.Errorf("model API: response has no choices: %s", reason)
	}
	c := out.Choices[0]
	if c.FinishReason == "error" || len(c.Error) > 0 && string(c.Error) != "null" {
		return out, llmAttempts, 0, fmt.Errorf("model API: the reply broke off with an error: %s", apiMessage(c.Error))
	}
	return out, 0, 0, nil
}
