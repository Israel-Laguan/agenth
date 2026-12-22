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
	date := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(http.TimeFormat) }
	for name, c := range map[string]struct {
		status, failures int
		retryAfter       string
		requests         int
		wait             time.Duration
		err              string
	}{
		"rate limit clears":   {429, 6, "", 7, 0, ""},
		"rate limit stays":    {429, 99, "", 7, 0, "429"},
		"server error stays":  {503, 99, "", 4, 0, "503"},
		"bad request":         {400, 99, "1", 1, 0, "400"},
		"waits as told":       {429, 1, "1", 2, time.Second, ""},
		"waits until a date":  {503, 1, date(3 * time.Second), 2, time.Second, ""},
		"date in the past":    {429, 1, date(-time.Hour), 2, 0, ""},
		"quota spent for now": {429, 99, "3600", 1, 0, "retry after 1h0m0s"},
	} {
		requests := 0
		web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if requests++; requests <= c.failures {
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
