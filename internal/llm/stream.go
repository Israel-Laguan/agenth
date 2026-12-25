package llm

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"
)

// hostedSilence is how long an API may send nothing before the request is made
// again. It leaves time for that within agentd's default deadline of 10 minutes.
const hostedSilence = 4 * time.Minute

// LocalSilence is the same for a model nearby, which sends nothing while it
// reads a long prompt, and may be slow at that. It also goes for an API that
// refused to stream, which sends nothing until its reply is complete.
// shortcut: one that ignores "stream" gets hostedSilence; remember that it did
// if such an API needs longer. Changed in tests.
var LocalSilence = 10 * time.Minute

var errSilent = errors.New("the model API sent nothing")

func maxSilence(baseURL string, streams bool) time.Duration {
	if !streams {
		return LocalSilence
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return hostedSilence
	}
	host := strings.ToLower(u.Hostname())
	ip := net.ParseIP(host)
	if ip != nil && (ip.IsLoopback() || ip.IsPrivate()) || ip == nil && !strings.Contains(host, ".") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return LocalSilence
	}
	return hostedSilence
}

// watch ends the returned context after limit, unless alive is called before.
func watch(ctx context.Context, limit time.Duration) (_ context.Context, alive, stop func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(limit, func() { cancel(fmt.Errorf("%w for %s", errSilent, limit)) })
	return ctx, func() { timer.Reset(limit) }, func() {
		timer.Stop()
		cancel(nil)
	}
}

// aliveReader calls alive when it reads more than the blanks that some routers
// send to keep a connection open.
type aliveReader struct {
	io.Reader
	alive func()
}

func (r aliveReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if len(bytes.TrimSpace(p[:n])) > 0 {
		r.alive()
	}
	return n, err
}

// chunk is one event of a stream.
type chunk struct {
	Choices []struct {
		Delta struct {
			Content          json.RawMessage `json:"content"`
			Reasoning        *string         `json:"reasoning"`
			ReasoningContent *string         `json:"reasoning_content"`
			ReasoningDetails []object        `json:"reasoning_details"`
			ToolCalls        []callPiece     `json:"tool_calls"`
		} `json:"delta"`
		FinishReason       string          `json:"finish_reason"`
		NativeFinishReason string          `json:"native_finish_reason"`
		Error              json.RawMessage `json:"error"`
	} `json:"choices"`
	Usage  Usage           `json:"usage"`
	Object string          `json:"object"`
	Error  json.RawMessage `json:"error"`
}

type callPiece struct {
	Index *int `json:"index"`
	ToolCall
}

type object = map[string]json.RawMessage

// readStream puts the pieces of a reply together, into what the API would have
// sent without streaming. A reply that broke off has an error in its choice.
// An error comes with the usage that the API has reported until then.
// alive is called for each event, but not for a comment: a router can send those
// for as long as the model behind it hangs.
// shortcut: each "data:" line is taken for a whole event, as every API sends it;
// join the lines of an event if one does not.
func readStream(r io.Reader, alive func()) ([]byte, error) {
	var out Completion
	var choice Choice
	var parts, details []object
	var calls []callPiece
	text, started, done := "", false, false
	fail := func(err error) ([]byte, error) {
		used, _ := json.Marshal(Completion{Usage: out.Usage})
		return used, err
	}
	lines := bufio.NewReader(r)
	for !done {
		line, err := lines.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return fail(err)
		}
		ended := err == io.EOF
		data, isData := bytes.CutPrefix(line, []byte("data:"))
		data = bytes.TrimSpace(data)
		var c chunk
		switch {
		case !isData || len(data) == 0:
		case string(data) == "[DONE]":
			done = true
		case !json.Valid(data):
			choice.Error, started, done = brokenOff, true, true // cut in the middle of an event
		default:
			alive()
			if err := json.Unmarshal(data, &c); err != nil {
				return fail(fmt.Errorf("%w: %w", errShape, err))
			}
		}
		if c.Usage.TotalTokens > 0 {
			out.Usage = c.Usage
		}
		if c.Object == "error" { // from vLLM, with the message beside it
			c.Error = data
		}
		if len(c.Error) > 0 && string(c.Error) != "null" {
			choice.Error, started, done = c.Error, true, true
		}
		for _, piece := range c.Choices[:min(len(c.Choices), 1)] {
			started = true
			choice.FinishReason = cmp.Or(piece.FinishReason, choice.FinishReason)
			choice.NativeFinishReason = cmp.Or(piece.NativeFinishReason, choice.NativeFinishReason)
			if len(piece.Error) > 0 && string(piece.Error) != "null" {
				choice.Error = piece.Error
			}
			d := piece.Delta
			appendTo(&choice.Message.Reasoning, d.Reasoning)
			appendTo(&choice.Message.ReasoningContent, d.ReasoningContent)
			if d.ReasoningDetails != nil && details == nil {
				details = []object{} // some APIs want an empty list back too
			}
			for _, next := range d.ReasoningDetails {
				details = addDetail(details, next)
			}
			for _, next := range d.ToolCalls {
				calls = addCall(calls, next)
			}
			if bytes.HasPrefix(d.Content, []byte("[")) {
				if text != "" {
					parts, text = append(parts, textPart(text)), ""
				}
				if parts, err = addParts(parts, d.Content); err != nil {
					return fail(fmt.Errorf("%w: %w", errShape, err))
				}
				continue
			}
			var s string
			if len(d.Content) > 0 && json.Unmarshal(d.Content, &s) != nil {
				return fail(fmt.Errorf("%w: content is %.100s", errShape, d.Content))
			}
			if parts == nil {
				text += s
			} else if s != "" {
				parts = addPart(parts, textPart(s))
			}
		}
		if ended && !done {
			if started && choice.FinishReason == "" && choice.Error == nil {
				choice.Error = brokenOff // half a tool call must not run
			}
			done = true
		}
	}
	m := &choice.Message
	m.Role = "assistant"
	if text != "" {
		m.Content = &text
	}
	if parts != nil {
		m.Parts, _ = json.Marshal(parts) // it was read as JSON
	}
	if details != nil {
		raw, _ := json.Marshal(details)
		m.ReasoningDetails = (*json.RawMessage)(&raw)
	}
	for _, c := range calls {
		m.ToolCalls = append(m.ToolCalls, c.ToolCall)
	}
	if started {
		out.Choices = []Choice{choice}
	}
	return json.Marshal(out)
}

var brokenOff = json.RawMessage(`"the stream ended too early"`)

// errShape means the API sent JSON that agenth cannot read. It would again.
var errShape = errors.New("decode stream")

func appendTo(to **string, piece *string) {
	if piece == nil {
		return
	}
	text := *piece
	if *to != nil {
		text = **to + text
	}
	*to = &text
}

// addCall continues a call, or starts the next one. Some APIs give all calls the
// same index, or none, and some send a call again once it is complete.
func addCall(calls []callPiece, next callPiece) []callPiece {
	at := len(calls) - 1
	if next.Index != nil {
		for at >= 0 && (calls[at].Index == nil || *calls[at].Index != *next.Index) {
			at--
		}
	} else if next.ID == "" && next.Function.Name != "" {
		at = -1
	}
	if at < 0 || next.ID != "" && calls[at].ID != "" && next.ID != calls[at].ID {
		return append(calls, next)
	}
	c := &calls[at]
	c.ID = cmp.Or(c.ID, next.ID)
	c.Type = cmp.Or(c.Type, next.Type)
	c.Function.Name = cmp.Or(c.Function.Name, next.Function.Name)
	if c.ExtraContent == nil {
		c.ExtraContent = next.ExtraContent
	}
	if have := c.Function.Arguments; have != next.Function.Arguments || !json.Valid([]byte(have)) {
		c.Function.Arguments += next.Function.Arguments
	}
	return calls
}

// addDetail merges the pieces of OpenRouter's reasoning_details as its own SDK
// does: a text goes on until it has a signature, and encrypted ones stay apart.
func addDetail(all []object, next object) []object {
	if len(all) == 0 {
		return append(all, next)
	}
	last := all[len(all)-1]
	field := map[string]string{"reasoning.text": "text", "reasoning.summary": "summary"}[str(next["type"])]
	if field == "" || str(last["type"]) != str(next["type"]) || str(last["signature"]) != "" {
		return append(all, next)
	}
	join(last, next, field)
	return all
}

// addParts merges the pieces of a content list, such as Mistral's thinking and text.
func addParts(all []object, list json.RawMessage) ([]object, error) {
	var pieces []json.RawMessage
	if err := json.Unmarshal(list, &pieces); err != nil {
		return nil, err
	}
	for _, raw := range pieces {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			all = addPart(all, textPart(text))
			continue
		}
		var next object
		if err := json.Unmarshal(raw, &next); err != nil {
			return nil, err
		}
		all = addPart(all, next)
	}
	return all, nil
}

func addPart(all []object, next object) []object {
	kind := str(next["type"])
	if len(all) == 0 || str(all[len(all)-1]["type"]) != kind || kind != "text" && kind != "thinking" {
		return append(all, next)
	}
	last := all[len(all)-1]
	var a, b []object
	if json.Unmarshal(last[kind], &a) != nil || json.Unmarshal(next[kind], &b) != nil {
		join(last, next, kind)
		return all
	}
	for _, piece := range b {
		a = addPart(a, piece)
	}
	raw, _ := json.Marshal(a)
	next[kind] = raw
	join(last, next, "")
	return all
}

func textPart(text string) object {
	raw, _ := json.Marshal(text)
	return object{"type": json.RawMessage(`"text"`), "text": raw}
}

// join adds next to last: the text in field goes on, and other fields replace.
func join(last, next object, field string) {
	for k, v := range next {
		if k == field {
			v, _ = json.Marshal(str(last[k]) + str(v))
		}
		if !slices.Equal(v, []byte("null")) {
			last[k] = v
		}
	}
}

func str(raw json.RawMessage) (s string) {
	_ = json.Unmarshal(raw, &s)
	return s
}
