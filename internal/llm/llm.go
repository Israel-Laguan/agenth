// Package llm asks an OpenAI-compatible model API, and tries again where that can help.
package llm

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

// Client calls an OpenAI-compatible chat completions endpoint.
type Client struct {
	BaseURL string
	APIKey  string
	Model   string
	// ContextTokens is roughly how much history to send; 0 means no limit.
	ContextTokens int
	// RunTokens stops a run that has used this many; 0 means no limit.
	RunTokens int
	// RunTime stops a run that has taken this long; 0 means no limit.
	RunTime time.Duration
	// Params are more fields for the request body.
	Params map[string]json.RawMessage

	Retry func(string) // hears why a request is made again
}

// Message is one entry of the history.
type Message struct {
	Role       string     `json:"role"`
	Content    *string    `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	// Thinking goes back as it came: some APIs refuse a tool's result without it.
	Reasoning        *string          `json:"reasoning,omitempty"`
	ReasoningContent *string          `json:"reasoning_content,omitempty"`
	ReasoningDetails *json.RawMessage `json:"reasoning_details,omitempty"`

	Parts    json.RawMessage `json:"-"` // content that came as a list, such as Mistral's thinking and text
	Thinking string          `json:"-"` // from Parts
}

type plainMessage Message // without the methods below

func (m *Message) UnmarshalJSON(data []byte) error {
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
			m.Thinking += s
		}
		for _, t := range inner {
			m.Thinking += t.Text
		}
	}
	m.Content, m.Parts = &text, in.Content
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
func (m Message) MarshalJSON() ([]byte, error) {
	if m.Parts == nil {
		return json.Marshal(plainMessage(m))
	}
	return json.Marshal(struct {
		plainMessage
		Content json.RawMessage `json:"content"`
	}{plainMessage(m), m.Parts})
}

// ToolCall is a call the model asks for.
type ToolCall struct {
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

// Choice is a reply, with the reason it ended.
type Choice struct {
	Message            Message         `json:"message"`
	FinishReason       string          `json:"finish_reason"`
	NativeFinishReason string          `json:"native_finish_reason"` // OpenRouter's, from the provider
	Error              json.RawMessage `json:"error"`                // OpenRouter's, when the provider failed midway
}

// Cut reports whether the API says it cut the reply. Mistral says
// "model_length" when the context is full.
func (c Choice) Cut() bool {
	return c.FinishReason == "length" || c.FinishReason == "model_length" || c.NativeFinishReason == "length"
}

// Usage is what a request cost.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Completion is the answer to one request.
type Completion struct {
	Choices []Choice `json:"choices"`
	Usage   Usage    `json:"usage"`
	Failed  Usage    `json:"-"` // of the tries before this one
}

// ErrTooLong means the history does not fit the model's context.
var ErrTooLong = errors.New("the history is too long for the model")

// ErrRunTokens means the run used up Client.RunTokens.
var ErrRunTokens = errors.New("stopped: the run used up its token budget")

// ErrRunTime means the run took Client.RunTime.
var ErrRunTime = errors.New("stopped: the run used up its time budget")

// errNoStream means the API refused to stream, or to count tokens when it does.
var errNoStream = errors.New("streaming refused")

var aboutStream = regexp.MustCompile(`(?i)\bstream(ing|_options)?\b`)

// tooLong matches how OpenAI, Mistral, Anthropic, llama.cpp and others say that.
var tooLong = regexp.MustCompile(`(?i)context.?(length|window|size)|(prompt|input|request) is too (long|large)|too large for model`)

const (
	llmAttempts = 4
	// Waits double from RetryDelay, so these cover limits that reset each minute.
	rateLimitAttempts = 7
	// A longer Retry-After is a spent quota rather than a burst: fail at once.
	maxRetryAfter = 5 * time.Minute
)

var (
	// Silence ends a request long before this, which is for a reply without end.
	llmClient = &http.Client{Timeout: 30 * time.Minute}
	// RetryDelay is the first wait before a request is made again. Changed in tests.
	RetryDelay = time.Second
)

// Complete asks for the next message. tools are definitions as the API wants them.
func (l Client) Complete(ctx context.Context, messages []Message, tools []any) (Completion, error) {
	req := map[string]any{"model": l.Model, "messages": messages, "stream": true, "stream_options": map[string]bool{"include_usage": true}}
	for k, v := range l.Params {
		req[k] = v
	}
	if len(tools) > 0 {
		req["tools"] = tools
	}
	body, err := json.Marshal(req)
	if err != nil {
		return Completion{}, err
	}
	var failed Usage
	tries := map[int]int{} // by limit, so a wait for a rate limit does not use up the tries of a broken reply
	for {
		out, attempts, wait, err := l.post(ctx, body)
		out.Failed = failed
		if errors.Is(err, errNoStream) {
			delete(req, "stream")
			delete(req, "stream_options")
			if body, err = json.Marshal(req); err != nil {
				return out, err
			}
			continue
		}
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
			return Completion{Failed: failed}, ErrRunTokens
		}
		wait = max(wait, RetryDelay<<(tries[attempts]-1))
		if l.Retry != nil {
			reason := err.Error()
			l.Retry(fmt.Sprintf("%s; trying again in %s", reason[:min(len(reason), 200)], wait.Round(time.Second)))
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// Cut reports whether a reply with tool calls was cut at its token limit. Some
// APIs then still say "tool_calls", and even close the JSON of half a call.
func (l Client) Cut(out Completion) bool {
	if out.Choices[0].Cut() {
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
	if text == "" || json.Valid(body) {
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
func (l Client) post(ctx context.Context, body []byte) (out Completion, attempts int, wait time.Duration, err error) {
	streams := bytes.Contains(body, []byte(`"stream":true`))
	ctx, alive, stop := watch(ctx, maxSilence(l.BaseURL, streams))
	defer stop()
	defer func() {
		if cause := context.Cause(ctx); err != nil && errors.Is(cause, errSilent) {
			err = cause
		}
	}()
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
	var data []byte
	if resp.StatusCode == http.StatusOK && strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		data, err = readStream(resp.Body, alive)
	} else { // some servers ignore "stream"
		data, err = io.ReadAll(aliveReader{resp.Body, alive})
	}
	if err != nil {
		_ = json.Unmarshal(data, &out) // the usage, if there is any
	}
	if errors.Is(err, errShape) {
		return out, 0, 0, fmt.Errorf("model API: %w", err)
	}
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
			err = fmt.Errorf("%w: %w", ErrTooLong, err)
		} else if (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity) &&
			aboutStream.Match(data) && streams {
			err = fmt.Errorf("%w: %w", errNoStream, err)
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
