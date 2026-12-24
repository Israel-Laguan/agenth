package acpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"strconv"
	"sync/atomic"

	acp "github.com/coder/acp-go-sdk"
)

// The SDK ends the connection at sdkLine bytes. maxLine leaves room for what accept adds.
const (
	sdkLine = 10 << 20
	maxLine = sdkLine - 1024
)

const tooLongLine = "the message is longer than 10 MB"

// cancelsKey tells Prompt how many cancels came before its prompt.
const cancelsKey = "agenth/cancels"

// requestKey tells Prompt its request's id, by which the parent can cancel it.
const requestKey = "agenth/request"

const cancelRequest = "$/cancel_request"

// request is a prompt that has not ended. ctx ends when the parent cancels it by its id.
type request struct {
	ctx    context.Context
	cancel context.CancelFunc
}

// readInput hands the parent's messages to the SDK, and deals with those it gets
// wrong: long lines, bad JSON, and a cancel that overtakes its prompt.
// It shares out with the SDK, so out must take concurrent writes, as files do.
func (a *acpAgent) readInput(in io.Reader, sdk *io.PipeWriter, out io.Writer) {
	r := bufio.NewReader(in)
	for {
		line, long, err := readLine(r)
		switch {
		case long:
			refuse(out, line, -32600, tooLongLine)
		case len(bytes.TrimSpace(line)) > 0:
			if line = a.accept(line, out); line != nil {
				if isRequest(line) {
					a.unanswered.Add(1)
				}
				if _, err := sdk.Write(append(bytes.TrimSpace(line), '\n')); err != nil {
					return
				}
			}
		}
		if err != nil {
			_ = sdk.CloseWithError(err)
			return
		}
	}
}

// isRequest reports whether the SDK will answer line. It drops a line whose
// fields have other types than these.
func isRequest(line []byte) bool {
	var msg struct {
		JSONRPC string            `json:"jsonrpc"`
		ID      *json.RawMessage  `json:"id"`
		Method  string            `json:"method"`
		Error   *acp.RequestError `json:"error"`
	}
	return json.Unmarshal(line, &msg) == nil && msg.ID != nil && msg.Method != ""
}

// countAnswers takes each answer the SDK has written off left. The SDK writes
// one message at a time, and only an answer has no method.
type countAnswers struct {
	io.Writer
	left *atomic.Int64
}

func (c countAnswers) Write(line []byte) (int, error) {
	n, err := c.Writer.Write(line)
	var msg struct {
		Method string `json:"method"`
	}
	if json.Unmarshal(line, &msg) == nil && msg.Method == "" {
		c.left.Add(-1)
	}
	return n, err
}

// readLine returns only the start of a line that is too long.
func readLine(r *bufio.Reader) (line []byte, long bool, err error) {
	for {
		part, err := r.ReadSlice('\n')
		if long = long || len(line)+len(part) > maxLine; !long {
			line = append(line, part...)
		}
		if err != bufio.ErrBufferFull {
			return line, long, err
		}
	}
}

// accept returns what the SDK should get for a line, or nil for nothing.
func (a *acpAgent) accept(line []byte, out io.Writer) []byte {
	var msg struct {
		JSONRPC string                     `json:"jsonrpc"`
		ID      json.RawMessage            `json:"id,omitempty"`
		Method  string                     `json:"method"`
		Params  map[string]json.RawMessage `json:"params"`
	}
	if !json.Valid(line) {
		refuse(out, nil, -32700, "the message is not valid JSON")
		return nil
	}
	if !bytes.HasPrefix(bytes.TrimSpace(line), []byte("{")) {
		refuse(out, nil, -32600, "the message is not a JSON object")
		return nil
	}
	if json.Unmarshal(line, &msg) == nil && msg.Method == cancelRequest {
		if r, ok := a.requests.Load(requestName(msg.Params["requestId"])); ok && msg.ID == nil {
			r.(request).cancel()
			return nil // the SDK would answer with an error if the prompt has not started
		}
		return line // the SDK cancels other requests
	}
	if json.Unmarshal(line, &msg) != nil || msg.Method != acp.AgentMethodSessionPrompt && msg.Method != acp.AgentMethodSessionCancel {
		return line
	}
	var id acp.SessionId
	_ = json.Unmarshal(msg.Params["sessionId"], &id)
	s, err := a.session(id)
	if err != nil {
		return line // the SDK reports it
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if msg.Method == acp.AgentMethodSessionCancel {
		s.cancels++
		s.cancel()
		return nil
	}
	meta := map[string]any{}
	_ = json.Unmarshal(msg.Params["_meta"], &meta)
	if meta == nil { // it was null
		meta = map[string]any{}
	}
	meta[cancelsKey] = s.cancels
	meta[requestKey] = requestName(msg.ID)
	raw, err := json.Marshal(meta)
	if err != nil {
		return line
	}
	msg.Params["_meta"] = raw
	var changed bytes.Buffer
	enc := json.NewEncoder(&changed)
	enc.SetEscapeHTML(false) // it could make the line too long
	if enc.Encode(msg) != nil {
		return line
	}
	if changed.Len() >= sdkLine { // encoding makes some characters longer
		refuse(out, line, -32600, tooLongLine)
		return nil
	}
	ctx, cancel := context.WithCancel(s.ctx)
	a.requests.Store(requestName(msg.ID), request{ctx, cancel})
	return changed.Bytes()
}

// requestName is the same for every way to spell an id in JSON, and differs
// between "1" and 1.
func requestName(id json.RawMessage) string {
	var value any
	_ = json.Unmarshal(id, &value)
	switch v := value.(type) {
	case string:
		return strconv.Quote(v)
	case float64:
		if math.Abs(v) < 1<<53 { // from there on two numbers can look the same
			return strconv.FormatFloat(v, 'g', -1, 64)
		}
	}
	return string(id)
}

// refuse answers a message that the SDK does not get to see.
func refuse(out io.Writer, line []byte, code int, reason string) {
	reply, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": requestID(line), "error": map[string]any{"code": code, "message": reason},
	})
	_, _ = out.Write(append(reply, '\n')) // a failure means the parent is gone
}

// requestID finds the id of a message that may be cut; nil if there is none.
func requestID(line []byte) json.RawMessage {
	d := json.NewDecoder(bytes.NewReader(line))
	if _, err := d.Token(); err != nil {
		return nil
	}
	for d.More() {
		key, err := d.Token()
		var value json.RawMessage
		if err != nil || d.Decode(&value) != nil {
			return nil
		}
		if key == "id" {
			return value
		}
	}
	return nil
}
