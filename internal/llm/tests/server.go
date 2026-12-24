// Package tests has the tests of llm, and a model API for those of other packages.
package tests

import (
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
			reply = rest
		}
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(web.Close)
	return llm.Client{BaseURL: web.URL}, &got
}
