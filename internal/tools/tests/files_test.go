package tests

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteAndEditFiles(t *testing.T) {
	s, dir, err := newSet(t)
	if err != nil {
		t.Fatal(err)
	}
	const maxEdit = 10 << 20
	path := filepath.Join(dir, "sub", "f")
	run := func(tool string, args map[string]string) error {
		raw, _ := json.Marshal(args)
		_, err := call(s, tool, string(raw))
		return err
	}
	for _, c := range []struct {
		err  error
		want string
	}{
		{run("write_file", map[string]string{"path": "sub/f", "content": "a long first text"}), ""},
		{run("write_file", map[string]string{"path": "sub/f", "content": "one two"}), ""},
		{run("edit_file", map[string]string{"path": "sub/f", "old": "one ", "new": ""}), ""},
		{run("write_file", map[string]string{"path": "../f", "content": "x"}), "escapes"},
		{run("edit_file", map[string]string{"path": "none", "old": "a", "new": "b"}), "no such file"},
	} {
		if (c.err == nil) != (c.want == "") || c.err != nil && !strings.Contains(c.err.Error(), c.want) {
			t.Errorf("err %v, want %q", c.err, c.want)
		}
	}
	if got, err := os.ReadFile(path); string(got) != "two" {
		t.Errorf("%q, %v", got, err)
	}

	// Refused files stay as they are.
	for size, refused := range map[int64]bool{maxEdit: false, maxEdit + 1: true} {
		if err := os.Truncate(path, size); err != nil {
			t.Fatal(err)
		}
		if err := run("write_file", map[string]string{"path": "sub/f", "content": "x"}); err == nil {
			t.Errorf("%d bytes: overwritten", size)
		}
		if err := run("edit_file", map[string]string{"path": "sub/f", "old": "two", "new": "2wo"}); (err != nil) != refused {
			t.Errorf("%d bytes: err %v", size, err)
		}
		if info, err := os.Stat(path); err != nil || info.Size() != size {
			t.Errorf("%d bytes: %v, %v", size, info, err)
		}
		if err := os.WriteFile(path, []byte("two"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
