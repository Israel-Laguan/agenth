package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Israel-Laguan/agenth/internal/llm"
)

// streamed serves one stream after another, and counts them. A stream is the
// data of its events; "wait" is a pause, and other text goes out as it is.
func streamed(t *testing.T, streams ...[]string) (client llm.Client, requests *[]string) {
	t.Helper()
	rest, _ := Serve(t)
	var got []string
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = append(got, string(body))
		if len(streams) == 0 {
			Answer(w, body, `{"choices":[{"message":{"content":"done"}}]}`)
			return
		}
		events := streams[0]
		streams = streams[1:]
		w.Header().Set("Content-Type", "Text/Event-Stream; charset=utf-8")
		for _, event := range events {
			switch {
			case event == "wait":
				select {
				case <-time.After(60 * time.Millisecond):
				case <-r.Context().Done():
				}
			case strings.HasPrefix(event, "{") || event == "[DONE]":
				_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
			default:
				_, _ = fmt.Fprint(w, event)
			}
			w.(http.Flusher).Flush()
		}
	}))
	t.Cleanup(web.Close)
	rest.BaseURL = web.URL
	return rest, &got
}

func delta(fields string) string {
	return `{"choices":[{"index":0,"delta":{` + fields + `},"finish_reason":null}]}`
}

const stop = `{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`

func TestStreamShapes(t *testing.T) {
	call := func(fields string) string { return delta(`"tool_calls":[{` + fields + `}]`) }
	for name, c := range map[string]struct {
		events []string
		want   string // the message, as it goes back to the API
	}{
		"text": {[]string{": hi\n\n", "event: x\nid: 1\n", delta(`"role":"assistant","content":""`), delta(`"content":"a"`), delta(`"content":"b"`), stop},
			`{"role":"assistant","content":"ab"}`},
		"Windows line ends, no space": {[]string{"data:" + delta(`"content":"a"`) + "\r\n\r\n", "data:" + stop + "\r\n\r\n"},
			`{"role":"assistant","content":"a"}`},
		"calls in pieces": {[]string{
			call(`"index":0,"id":"a","type":"function","function":{"name":"f","arguments":""}`), call(`"index":0,"function":{"arguments":"{\"x\""}`),
			call(`"index":1,"id":"b","type":"function","function":{"name":"g","arguments":"{"}`), call(`"index":0,"function":{"arguments":":1}"}`),
			call(`"index":1,"id":"b","type":"function","function":{"name":"g","arguments":"}"}`), stop},
			`{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}},{"id":"b","type":"function","function":{"name":"g","arguments":"{}"}}]}`},
		"whole calls with one index, and a signature": {[]string{
			call(`"index":0,"id":"a","type":"function","function":{"name":"f","arguments":"{}"},"extra_content":{"google":{"thought_signature":"s"}}`),
			call(`"index":0,"id":"b","type":"function","function":{"name":"f","arguments":"{}"}`), stop},
			`{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"},"extra_content":{"google":{"thought_signature":"s"}}},{"id":"b","type":"function","function":{"name":"f","arguments":"{}"}}]}`},
		"calls without index or id": {[]string{
			call(`"function":{"name":"f","arguments":"{\"x\""}`), call(`"function":{"arguments":":1}"}`), call(`"function":{"name":"g","arguments":{"y":2}}`), stop},
			`{"role":"assistant","content":null,"tool_calls":[{"id":"","type":"","function":{"name":"f","arguments":"{\"x\":1}"}},{"id":"","type":"","function":{"name":"g","arguments":"{\"y\":2}"}}]}`},
		"a call sent again whole": {[]string{
			call(`"index":0,"id":"a","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}`), call(`"index":0,"id":"a","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}`), stop},
			`{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}}]}`},
		"thinking": {[]string{delta(`"reasoning_content":""`), delta(`"reasoning":"a","reasoning_details":[]`), delta(`"reasoning":"b"`), delta(`"content":"c"`), stop},
			`{"role":"assistant","content":"c","reasoning":"ab","reasoning_content":"","reasoning_details":[]}`},
		"reasoning_details": {[]string{
			delta(`"reasoning_details":[{"type":"reasoning.text","text":"a","index":0}]`), delta(`"reasoning_details":[{"type":"reasoning.text","text":"b","signature":null}]`),
			delta(`"reasoning_details":[{"type":"reasoning.text","text":"","signature":"s"}]`), delta(`"reasoning_details":[{"type":"reasoning.text","text":"c"}]`),
			delta(`"reasoning_details":[{"type":"reasoning.encrypted","data":"x"},{"type":"reasoning.encrypted","data":"y"}]`), stop},
			`{"role":"assistant","content":null,"reasoning_details":[{"index":0,"signature":"s","text":"ab","type":"reasoning.text"},{"text":"c","type":"reasoning.text"},{"data":"x","type":"reasoning.encrypted"},{"data":"y","type":"reasoning.encrypted"}]}`},
		"content as a list": {[]string{
			delta(`"content":[{"type":"thinking","thinking":[{"type":"text","text":"a"}]}]`),
			delta(`"content":[{"type":"thinking","thinking":[{"type":"text","text":"b"}],"closed":true},{"type":"text","text":"c"}]`), delta(`"content":"d"`), stop},
			`{"role":"assistant","content":[{"closed":true,"thinking":[{"text":"ab","type":"text"}],"type":"thinking"},{"text":"cd","type":"text"}]}`},
	} {
		client, got := streamed(t, append(c.events, "[DONE]"))
		out, err := client.Complete(context.Background(), nil, nil)
		if err != nil || len(*got) != 1 {
			t.Errorf("%s: %d requests, err %v", name, len(*got), err)
			continue
		}
		if sent, _ := json.Marshal(out.Choices[0].Message); string(sent) != c.want {
			t.Errorf("%s:\n got %s\nwant %s", name, sent, c.want)
		}
		if out.Usage.TotalTokens != 3 || out.Choices[0].FinishReason != "stop" {
			t.Errorf("%s: usage %+v, finish %q", name, out.Usage, out.Choices[0].FinishReason)
		}
	}
}

// A reply that broke off can hold half a tool call, so it is asked for again.
func TestBrokenStreamsAreRetried(t *testing.T) {
	defer func(d time.Duration) { llm.LocalSilence = d }(llm.LocalSilence)
	llm.LocalSilence = 100 * time.Millisecond
	half := delta(`"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}]`)
	usage := `{"choices":[{"delta":{}}],"usage":{"total_tokens":3}}`
	comment := ": still working\n\n"
	for name, c := range map[string]struct {
		events []string
		reason string
	}{
		"ends early":            {[]string{half, usage}, "the stream ended too early"},
		"ends within an event":  {[]string{half, usage, `data: {"choices":[{"del`}, "the stream ended too early"},
		"nothing at all":        {nil, "no choices"},
		"error at the end":      {[]string{half, usage, `{"error":{"code":502,"message":"provider gone"},"choices":[{"delta":{},"finish_reason":"error"}]}`}, "502: provider gone"},
		"error of vLLM":         {[]string{half, usage, `{"object":"error","message":"out of blocks","code":500}`, "[DONE]"}, "500: out of blocks"},
		"silent from the start": {[]string{"wait", "wait", "wait", half}, "sent nothing for 100ms"},
		"silent later":          {[]string{half, usage, "wait", "wait", "wait", stop}, "sent nothing for 100ms"},
		"only comments":         {[]string{comment, "wait", comment, "wait", comment, "wait", comment, stop}, "sent nothing for 100ms"},
	} {
		client, got := streamed(t, c.events)
		var reasons []string
		client.Retry = func(reason string) { reasons = append(reasons, reason) }
		out, err := client.Complete(context.Background(), nil, nil)
		if err != nil || len(*got) != 2 || *out.Choices[0].Message.Content != "done" || len(out.Choices[0].Message.ToolCalls) != 0 {
			t.Errorf("%s: %d requests, err %v, %+v", name, len(*got), err, out)
		}
		if !strings.Contains(strings.Join(reasons, "|"), c.reason) {
			t.Errorf("%s: reasons %q, want %q", name, reasons, c.reason)
		}
		if slices.Contains(c.events, usage) && out.Failed.TotalTokens != 3 {
			t.Errorf("%s: %d tokens counted", name, out.Failed.TotalTokens)
		}
	}
	// Slow is not silent, however long it takes in all.
	client, got := streamed(t, []string{"wait", delta(`"content":"a"`), "wait", delta(`"content":"b"`), "wait", delta(`"content":"c"`), "wait", stop})
	if out, err := client.Complete(context.Background(), nil, nil); err != nil || len(*got) != 1 || *out.Choices[0].Message.Content != "abc" {
		t.Errorf("slow: %d requests, err %v", len(*got), err)
	}
	// The same goes for an API that ignores "stream", but blanks are no data.
	for piece, want := range map[string]int{`"content":"done",`: 1, "  ": 2} {
		var requests atomic.Int32
		web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"choices":[{"message":{`)
			slow := requests.Add(1) == 1
			for i := 0; slow && i < 4; i++ {
				_, _ = fmt.Fprint(w, piece)
				w.(http.Flusher).Flush()
				time.Sleep(60 * time.Millisecond)
			}
			_, _ = fmt.Fprint(w, `"role":"assistant"}}]}`)
		}))
		client := client
		client.BaseURL = web.URL
		tries := 1
		client.Retry = func(string) { tries++ }
		if _, err := client.Complete(context.Background(), nil, nil); err != nil || tries != want {
			t.Errorf("plain JSON with %q: %d tries, want %d, err %v", piece, tries, want, err)
		}
		web.Close()
	}
	// What agenth cannot read would come again, and cost tokens each time.
	client, got = streamed(t, []string{delta(`"content":7`)})
	if _, err := client.Complete(context.Background(), nil, nil); err == nil || len(*got) != 1 {
		t.Errorf("odd shape: %d requests, err %v", len(*got), err)
	}
}

func TestStreamingCanBeRefused(t *testing.T) {
	refusal := `400|{"error":{"message":"stream_options is not supported"}}`
	client, got := Serve(t, refusal, `{"choices":[{"message":{"content":"plain"}}]}`)
	if out, err := client.Complete(context.Background(), nil, nil); err != nil || *out.Choices[0].Message.Content != "plain" || len(*got) != 2 {
		t.Errorf("%d requests, err %v", len(*got), err)
	}
	if !strings.Contains((*got)[0], `"stream":true`) || !strings.Contains((*got)[0], `"include_usage":true`) || strings.Contains((*got)[1], "stream") {
		t.Errorf("requests %q", *got)
	}
	// It is not taken for a reason to ask forever, nor for one that is not there.
	for _, reply := range []string{refusal, `400|{"error":"upstream said no"}`} {
		client, got = Serve(t, reply, reply, reply)
		want := 2
		if strings.Contains(reply, "upstream") {
			want = 1
		}
		// A tool can have a field of that name.
		tool := json.RawMessage(`{"type":"function","function":{"name":"f","parameters":{"properties":{"stream":true}}}}`)
		if _, err := client.Complete(context.Background(), nil, []any{tool}); err == nil || len(*got) != want || strings.Contains(err.Error(), "refused") {
			t.Errorf("%s: %d requests, err %v", reply, len(*got), err)
		}
	}
}
