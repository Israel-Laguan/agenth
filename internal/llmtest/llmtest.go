// Package llmtest is a model API for tests.
package llmtest

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Serve answers with one body after another, then says "done". A body can start
// with a status, as in "400|no". It returns the URL and the requests so far.
func Serve(t *testing.T, replies ...string) (url string, requests *[]string) {
	t.Helper()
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
	return web.URL, &got
}
