package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The check is on the open file, so a pipe that gets there late is refused too.
func TestOpenDoesNotWaitForAPipe(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	pipe := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	try := func(name string) {
		for _, flag := range []int{os.O_RDONLY, os.O_RDWR, os.O_WRONLY | os.O_CREATE} {
			done := make(chan error, 1)
			go func() { _, _, err := openRegular(root, "pipe", flag); done <- err }()
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), "not a regular file") {
					t.Errorf("%s, flag %d: err %v", name, flag, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("%s, flag %d: it waits", name, flag)
			}
		}
	}
	try("nobody at the other end")
	other, err := os.OpenFile(pipe, os.O_RDWR, 0) // both ends
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	try("somebody at the other end")
}

func TestWriteAndEditFiles(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	path := filepath.Join(dir, "sub", "f")
	call := func(tool func(*os.Root, string, json.RawMessage) (string, error), args map[string]string) error {
		raw, _ := json.Marshal(args)
		_, err := tool(root, dir, raw)
		return err
	}
	for _, c := range []struct {
		err  error
		want string
	}{
		{call(writeFile, map[string]string{"path": "sub/f", "content": "a long first text"}), ""},
		{call(writeFile, map[string]string{"path": "sub/f", "content": "one two"}), ""},
		{call(editFile, map[string]string{"path": "sub/f", "old": "one ", "new": ""}), ""},
		{call(writeFile, map[string]string{"path": "../f", "content": "x"}), "escapes"},
		{call(editFile, map[string]string{"path": "none", "old": "a", "new": "b"}), "no such file"},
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
		if err := call(writeFile, map[string]string{"path": "sub/f", "content": "x"}); err == nil {
			t.Errorf("%d bytes: overwritten", size)
		}
		if err := call(editFile, map[string]string{"path": "sub/f", "old": "two", "new": "2wo"}); (err != nil) != refused {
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
