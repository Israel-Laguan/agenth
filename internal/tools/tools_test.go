package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newSet(t *testing.T) (*Set, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(context.Background(), root, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(); _ = root.Close() })
	return s, dir
}

func TestSandboxNeedsTheKeyFile(t *testing.T) {
	if s, err := New(context.Background(), nil, t.TempDir(), Options{Sandbox: true}); err == nil || !strings.Contains(err.Error(), "KeyFile") {
		t.Errorf("%v, err %v", s, err)
	}
}

func TestToolArguments(t *testing.T) {
	left := &groups{}
	run := func(args string) (string, error) {
		return runBash(context.Background(), t.TempDir(), nil, left, []byte(args))
	}
	for _, args := range []string{`{}`, `null`, `{"cmd":"ls"}`, `{"command":"ls","timeout_seconds":"soon"}`} {
		if _, err := run(args); !errors.Is(err, ErrBadArgs) {
			t.Errorf("%s: err %v", args, err)
		}
	}
	for _, seconds := range []string{`"1"`, `1.0`, `0.5`} {
		if _, err := run(`{"command":"sleep 5","timeout_seconds":` + seconds + `}`); err == nil || !strings.Contains(err.Error(), "killed after") {
			t.Errorf("%s: err %v", seconds, err)
		}
	}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	_ = os.WriteFile(filepath.Join(dir, "f"), []byte("one"), 0o600)
	if _, err := editFile(root, dir, []byte(`{"path":"f","old":"one","new":"one"}`)); err == nil {
		t.Error("an edit that changes nothing succeeded")
	}
}

func TestPipesDoNotHideFailures(t *testing.T) {
	for command, failed := range map[string]bool{
		"false | tail -5":                                    true,
		"(echo a; exit 3) 2>&1 |& cat":                       true,
		"set -eu; true && false | tee out":                   true,
		"echo x | tail nope":                                 true,
		"! true | tail":                                      true,
		"! false | tail":                                     true,  // "!" turns the status of tail
		"yes | head -1":                                      false, // stopped by head
		"true | tail":                                        false,
		"false | tail; echo ok":                              false,
		"false | tail || true":                               false,
		"grep nope /dev/null | wc -l":                        false,
		"cat <<E\nfalse | tail\nE":                           false,
		"echo 'a | tail \\'":                                 false,
		"exit 0; false | tail":                               false,
		"for i in 1; do echo a | tail; done":                 false,
		"! grep -q '| tail' /dev/null":                       false, // not a pipe
		"! grep -q \"| tail 'x'\" /dev/null":                 false,
		"if grep -q '| tail' /dev/null; then echo found; fi": false,
		"if false | tail | grep x | head; then :; fi":        false,
		"if ! false | tail; then echo a; fi":                 false,
		"! grep -q '| tail'\"'\" /dev/null":                  false,
		"# don't\nfalse | tail":                              true,
		"cat <<E\ndon't\nE\nfalse | tail":                    true,
		"echo \"it's\"; false | tail":                        true,
		"false | tee 'my out';\n":                            true,
	} {
		raw, _ := json.Marshal(map[string]string{"command": command})
		if out, err := runBash(context.Background(), t.TempDir(), nil, &groups{}, raw); (err != nil) != failed {
			t.Errorf("%s: %q, %v", command, out, err)
		}
	}
}
