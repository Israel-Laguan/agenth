// Package tests has the tests of llm, and a model API for those of other packages.
package tests

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Israel-Laguan/agenth/internal/llm"
)

// Serve answers with one body after another, then says "done". A body can start
// with a status, as in "400|no". It returns a client that retries without a wait, and the requests so far.
func Serve(t *testing.T, replies ...string) (client llm.Client, requests *[]string) {
	t.Helper()
	old := llm.RetryDelay
	llm.RetryDelay = time.Millisecond
	t.Cleanup(func() { llm.RetryDelay = old })
	var mu sync.Mutex
	var got []string
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			panic(err)
		}
		mu.Lock()
		defer mu.Unlock()
		got = append(got, string(body))
		reply := `{"choices":[{"message":{"content":"done"}}]}`
		if len(replies) > 0 {
			reply, replies = replies[0], replies[1:]
		}
		if status, rest, ok := strings.Cut(reply, "|"); ok {
			code := 0
			_, _ = fmt.Sscan(status, &code)
			w.WriteHeader(code)
			_, _ = w.Write([]byte(rest))
			return
		}
		Answer(w, body, reply)
	}))
	t.Cleanup(web.Close)
	return llm.Client{BaseURL: web.URL}, &got
}

// Answer sends reply, which is what an API says without streaming. If request
// asks for a stream, it sends the same in small pieces.
func Answer(w http.ResponseWriter, request []byte, reply string) {
	var asked struct{ Stream bool }
	_ = json.Unmarshal(request, &asked)
	var whole struct {
		Choices []map[string]json.RawMessage
		Usage   json.RawMessage
	}
	if !asked.Stream || json.Unmarshal([]byte(reply), &whole) != nil || len(whole.Choices) == 0 {
		_, _ = w.Write([]byte(reply))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	choice := whole.Choices[0]
	var message map[string]json.RawMessage
	_ = json.Unmarshal(choice["message"], &message)
	delete(choice, "message")
	send := func(field, value string) {
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{%q:%s},\"finish_reason\":null}],\"usage\":null}\n\n", field, value)
		w.(http.Flusher).Flush()
	}
	_, _ = fmt.Fprint(w, ": working\n\n")
	send("role", `"assistant"`)
	for _, field := range []string{"reasoning", "reasoning_content", "reasoning_details", "content"} {
		var list []json.RawMessage
		var text string
		switch raw := message[field]; {
		case len(raw) == 0:
		case json.Unmarshal(raw, &list) == nil && len(list) > 0:
			for _, item := range list {
				send(field, "["+string(item)+"]")
			}
		case json.Unmarshal(raw, &text) == nil && text != "":
			for _, half := range halves(text) {
				send(field, half)
			}
		default:
			send(field, string(raw))
		}
	}
	var calls []map[string]json.RawMessage
	_ = json.Unmarshal(message["tool_calls"], &calls)
	for i, call := range calls {
		var function map[string]json.RawMessage
		_ = json.Unmarshal(call["function"], &function)
		var arguments string
		if json.Unmarshal(function["arguments"], &arguments) == nil {
			function["arguments"] = json.RawMessage(`""`)
		}
		call["function"], _ = json.Marshal(function)
		call["index"] = json.RawMessage(fmt.Sprint(i))
		raw, _ := json.Marshal(call)
		send("tool_calls", "["+string(raw)+"]")
		if arguments != "" {
			for _, half := range halves(arguments) {
				send("tool_calls", fmt.Sprintf(`[{"index":%d,"function":{"arguments":%s}}]`, i, half))
			}
		}
	}
	choice["delta"] = json.RawMessage(`{}`)
	last, _ := json.Marshal(choice)
	_, _ = fmt.Fprintf(w, "data: {\"choices\":[%s]}\n\n", last)
	if len(whole.Usage) > 0 {
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[],\"usage\":%s}\n\n", whole.Usage)
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}

func halves(text string) (out []string) {
	letters := []rune(text)
	for _, half := range [][]rune{letters[:len(letters)/2], letters[len(letters)/2:]} {
		raw, _ := json.Marshal(string(half))
		out = append(out, string(raw))
	}
	return out
}
