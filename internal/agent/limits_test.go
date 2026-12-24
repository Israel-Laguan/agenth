package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestModelRetries(t *testing.T) {
	defer func(d time.Duration) { retryDelay = d }(retryDelay)
	retryDelay = time.Millisecond
	for name, c := range map[string]struct {
		status, failures int
		retryAfter       string
		dateIn           time.Duration // Retry-After as a date this far ahead
		requests         int
		wait             time.Duration
		err              string
	}{
		"rate limit clears":   {429, 6, "", 0, 7, 0, ""},
		"rate limit stays":    {429, 99, "", 0, 7, 0, "429"},
		"server error stays":  {503, 99, "", 0, 4, 0, "503"},
		"bad request":         {400, 99, "1", 0, 1, 0, "400"},
		"waits as told":       {429, 1, "1", 0, 2, time.Second, ""},
		"waits until a date":  {503, 1, "", 3 * time.Second, 2, time.Second, ""},
		"date in the past":    {429, 1, "", -time.Hour, 2, 0, ""},
		"quota spent for now": {429, 99, "3600", 0, 1, 0, "retry after 1h0m0s"},
	} {
		requests := 0
		web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if requests++; requests <= c.failures {
				if c.dateIn != 0 {
					c.retryAfter = time.Now().Add(c.dateIn).UTC().Format(http.TimeFormat)
				}
				w.Header().Set("Retry-After", c.retryAfter)
				w.WriteHeader(c.status)
				return
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
		}))
		start := time.Now()
		_, err := LLM{BaseURL: web.URL}.complete(context.Background(), nil, nil)
		took := time.Since(start)
		web.Close()
		if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: err %v, want %q", name, err, c.err)
		}
		if requests != c.requests || took < c.wait {
			t.Errorf("%s: %d requests in %s, want %d in at least %s", name, requests, took, c.requests, c.wait)
		}
	}
}

func TestErrorInsideReplyIsRetried(t *testing.T) {
	defer func(d time.Duration) { retryDelay = d }(retryDelay)
	retryDelay = time.Millisecond
	for name, c := range map[string]struct {
		limited, failures, requests int
		err                         string
	}{
		"clears":             {0, 3, 4, ""},
		"stays":              {0, 99, 4, "Network connection lost"},
		"after a rate limit": {5, 3, 9, ""},
	} {
		requests := 0
		web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			reply := `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`
			if requests++; requests <= c.limited {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			if requests <= c.limited+c.failures {
				reply = `{"choices":[{"message":{"content":"ha"},"finish_reason":"error","error":{"code":502,"message":"Network connection lost."}}]}`
			}
			_, _ = w.Write([]byte(reply))
		}))
		_, err := LLM{BaseURL: web.URL}.complete(context.Background(), nil, nil)
		web.Close()
		if requests != c.requests || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %d requests, err %v", name, requests, err)
		}
	}
}

func TestMCPCallTimesOut(t *testing.T) {
	defer func(d time.Duration) { mcpCallTimeout = d }(mcpCallTimeout)
	mcpCallTimeout = 100 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	server := mcp.NewServer(&mcp.Implementation{Name: "slow", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "hang"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		<-ctx.Done() // ignores its own cancellation, as a stuck server would
		return nil, nil, ctx.Err()
	})
	here, there := mcp.NewInMemoryTransports()
	if _, err := server.Connect(ctx, there, nil); err != nil {
		t.Fatal(err)
	}
	conn, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, here, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callMCP(ctx, conn, "hang", []byte("{}")); err == nil || !strings.Contains(err.Error(), "no answer after 100ms") {
		t.Errorf("err %v", err)
	}
}

func TestAPIErrorShowsOnlyItsMessage(t *testing.T) {
	for reply, want := range map[string]string{
		`400|{"error":{"code":400,"message":"bad field"},"user_id":"user_1"}`:                                            "model API: 400 Bad Request: bad field",
		`400|{"error":{"code":400,"message":"Provider returned error","metadata":{"raw":"{\"message\":\"no tools\"}"}}}`: "model API: 400 Bad Request: Provider returned error: no tools",
		`422|{"object":"error","message":{"detail":[{"msg":"extra field"}]}}`:                                            `model API: 422 Unprocessable Entity: {"detail":[{"msg":"extra field"}]}`,
		`400|{"error":"plain"}`:    "model API: 400 Bad Request: plain",
		`400|{"user_id":"user_1"}`: "model API: 400 Bad Request: the API gave no reason",
		"400| \n":                  "model API: 400 Bad Request: the API gave no reason",
		`400|not JSON`:             "model API: 400 Bad Request: not JSON",
	} {
		llm, _ := model(t, reply)
		if _, err := llm.complete(context.Background(), nil, nil); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %s", reply, err, want)
		}
	}
	// In a reply with status 200, only the code says that it is a rate limit.
	if got := apiMessage([]byte(`{"error":{"code":429,"message":"slow down"},"user_id":"user_1"}`)); got != "429: slow down" {
		t.Error(got)
	}
}
