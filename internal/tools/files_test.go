package tools

import (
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
