package acpserver

import "testing"

// Counting a line that the SDK never answers would delay the end.
func TestIsRequest(t *testing.T) {
	for line, want := range map[string]bool{
		`{"jsonrpc":"2.0","id":1,"method":"initialize"}`:              true,
		`{"id":"a","method":"nope"}`:                                  true,
		`{"jsonrpc":1,"id":1,"method":"initialize"}`:                  false,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","error":"no"}`: false,
		`{"jsonrpc":"2.0","id":null,"method":"session/cancel"}`:       false,
		`{"jsonrpc":"2.0","method":"session/cancel"}`:                 false,
		`{"jsonrpc":"2.0","id":1,"result":{}}`:                        false,
	} {
		if isRequest([]byte(line)) != want {
			t.Errorf("%s: want %v", line, want)
		}
	}
}
