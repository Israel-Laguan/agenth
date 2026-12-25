package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"

	"github.com/Israel-Laguan/agenth/internal/tools"
)

// newSet returns the tools for a new directory. The error is that of the servers.
func newSet(t *testing.T, servers ...acp.McpServer) (*tools.Set, string, error) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	s, err := tools.New(context.Background(), root, dir, tools.Options{Servers: servers})
	if err == nil {
		t.Cleanup(func() { _ = s.Close() })
	}
	return s, dir, err
}

// call runs a tool the way the agent does.
func call(s *tools.Set, name, args string) (string, error) {
	for _, tool := range s.List {
		if tool.Name == name {
			return tool.Run(context.Background(), json.RawMessage(args))
		}
	}
	return "", fmt.Errorf("no tool %s", name)
}

func TestSandboxNeedsTheKeyFile(t *testing.T) {
	if s, err := tools.New(context.Background(), nil, t.TempDir(), tools.Options{Sandbox: true}); err == nil || !strings.Contains(err.Error(), "KeyFile") {
		t.Errorf("%v, err %v", s, err)
	}
}

func TestToolArguments(t *testing.T) {
	s, dir, err := newSet(t)
	if err != nil {
		t.Fatal(err)
	}
	run := func(args string) (string, error) { return call(s, "bash", args) }
	for _, args := range []string{`{}`, `null`, `{"cmd":"ls"}`, `{"timeout_seconds":"soon"}`} {
		if _, err := run(args); !errors.Is(err, tools.ErrBadArgs) {
			t.Errorf("%s: err %v", args, err)
		}
	}
	for _, seconds := range []string{`"1"`, `1.0`, `0.5`} {
		if _, err := run(`{"command":"sleep 5","timeout_seconds":` + seconds + `}`); err == nil || !strings.Contains(err.Error(), "killed after") {
			t.Errorf("%s: err %v", seconds, err)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "f"), []byte("one"), 0o600)
	if _, err := call(s, "edit_file", `{"path":"f","old":"one","new":"one"}`); err == nil {
		t.Error("an edit that changes nothing succeeded")
	}
	for _, args := range []string{`{"command":"ls","timeout_seconds":"soon"}`, `{"command":"ls","workdir":"/"}`} {
		if _, err := run(args); err == nil || errors.Is(err, tools.ErrBadArgs) {
			t.Errorf("%s: err %v", args, err)
		}
	}
	for name, args := range map[string]string{ // ignored, append would lose the text that is there
		"read_file": `{"path":"f","offset":2}`, "write_file": `{"path":"f","content":"two","append":true}`, "edit_file": `{"path":"f","old":"one","new":"two","all":true}`,
	} {
		if _, err := call(s, name, args); err == nil || !strings.Contains(err.Error(), "unknown field") {
			t.Errorf("%s %s: err %v", name, args, err)
		}
	}
	if out, err := call(s, "read_file", `{"path":"f"}`); err != nil || out != "one" {
		t.Errorf("a refused call changed the file to %q, err %v", out, err)
	}
}

func TestPipesDoNotHideFailures(t *testing.T) {
	s, _, err := newSet(t)
	if err != nil {
		t.Fatal(err)
	}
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
		if out, err := call(s, "bash", string(raw)); (err != nil) != failed {
			t.Errorf("%s: %q, %v", command, out, err)
		}
	}
}
