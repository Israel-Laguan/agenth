package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

const (
	maxOutput      = 30_000
	defaultTimeout = 2 * time.Minute
	maxTimeout     = 30 * time.Minute
)

// builtinTools runs bash in box, or directly when box is nil.
func builtinTools(root *os.Root, dir string, box *sandbox) []Tool {
	return []Tool{
		{
			Name:        "bash",
			Title:       "bash",
			Description: "Run a bash command in the working directory. Returns stdout and stderr together; only the last 30000 bytes are kept.",
			Schema: object([]string{"command"}, map[string]any{
				"command":         prop("string", "The command to run"),
				"timeout_seconds": prop("integer", "Kill the command after this long (default 120, max 1800)"),
			}),
			Kind: acp.ToolKindExecute,
			Run:  func(ctx context.Context, args json.RawMessage) (string, error) { return runBash(ctx, dir, box, args) },
		},
		{
			Name:        "read_file",
			Title:       "read_file",
			Description: "Read a text file in the working directory. Only the first 30000 bytes are returned; use bash for other ranges.",
			Schema:      object([]string{"path"}, map[string]any{"path": prop("string", "File path")}),
			Kind:        acp.ToolKindRead,
			Run:         func(_ context.Context, args json.RawMessage) (string, error) { return readFile(root, dir, args) },
		},
		{
			Name:        "write_file",
			Title:       "write_file",
			Description: "Create or overwrite a file in the working directory. Creates parent directories. To change part of a file, use edit_file.",
			Schema: object([]string{"path", "content"}, map[string]any{
				"path": prop("string", "File path"), "content": prop("string", "The whole new file content"),
			}),
			Kind: acp.ToolKindEdit,
			Run:  func(_ context.Context, args json.RawMessage) (string, error) { return writeFile(root, dir, args) },
		},
		{
			Name:        "edit_file",
			Title:       "edit_file",
			Description: "Replace one piece of text in a file in the working directory. The old text must occur exactly once, so include enough around it.",
			Schema: object([]string{"path", "old", "new"}, map[string]any{
				"path": prop("string", "File path"), "old": prop("string", "The exact text to replace"), "new": prop("string", "The text to put in its place"),
			}),
			Kind: acp.ToolKindEdit,
			Run:  func(_ context.Context, args json.RawMessage) (string, error) { return editFile(root, dir, args) },
		},
	}
}

func object(required []string, props map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": props, "required": required}
}

func prop(kind, description string) map[string]any {
	return map[string]any{"type": kind, "description": description}
}

func runBash(ctx context.Context, dir string, box *sandbox, raw json.RawMessage) (string, error) {
	var args struct {
		Command string `json:"command"`
		Timeout int    `json:"timeout_seconds"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", err
	}
	timeout := defaultTimeout
	if args.Timeout > 0 {
		timeout = time.Duration(min(args.Timeout, int(maxTimeout.Seconds()))) * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", args.Command)
	if box != nil {
		cmd = box.command(ctx, args.Command)
	}
	cmd.Dir = dir
	cmd.Env = bashEnv()
	// Own process group, so a timeout or cancel also kills what bash started.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	var out tailBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		err = fmt.Errorf("killed after %s", timeout)
	}
	return out.String(), err
}

func readFile(root *os.Root, dir string, raw json.RawMessage) (string, error) {
	var args struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", err
	}
	return readText(root, relative(dir, args.Path))
}

// checkRegular refuses pipes and devices, which could block forever when opened.
func checkRegular(root *os.Root, path string) error {
	info, err := root.Stat(path)
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	return err
}

// readText returns up to maxOutput bytes of a file.
func readText(root *os.Root, path string) (string, error) {
	if err := checkRegular(root, path); err != nil {
		return "", err
	}
	f, err := root.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxOutput+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxOutput {
		return strings.ToValidUTF8(string(data[:maxOutput]), "") + "\n[file continues]", nil
	}
	return strings.ToValidUTF8(string(data), "\uFFFD"), nil
}

func writeFile(root *os.Root, dir string, raw json.RawMessage) (string, error) {
	var args struct {
		Path    string  `json:"path"`
		Content *string `json:"content"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", err
	}
	if args.Content == nil {
		return "", fmt.Errorf("content is required")
	}
	path := relative(dir, args.Path)
	if err := checkRegular(root, path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	// read_file and bash cut their output at maxOutput, so the model has not seen
	// such a file whole and would delete the rest.
	if info, err := root.Stat(path); err == nil && info.Size() > maxOutput {
		return "", errors.New("refused: the file is too large to have been read whole; change it with edit_file or bash")
	}
	if err := root.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := root.WriteFile(path, []byte(*args.Content), 0o644); err != nil {
		return "", err
	}
	return fmt.Sprintf("wrote %d bytes", len(*args.Content)), nil
}

func editFile(root *os.Root, dir string, raw json.RawMessage) (string, error) {
	var args struct {
		Path string  `json:"path"`
		Old  string  `json:"old"`
		New  *string `json:"new"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", err
	}
	if args.Old == "" || args.New == nil {
		return "", errors.New("old and new are required, and old cannot be empty")
	}
	path := relative(dir, args.Path)
	if err := checkRegular(root, path); err != nil {
		return "", err
	}
	data, err := root.ReadFile(path)
	if err != nil {
		return "", err
	}
	old := []byte(args.Old)
	at := bytes.Index(data, old)
	if at < 0 {
		return "", errors.New("the old text is not in the file")
	}
	if bytes.LastIndex(data, old) != at {
		return "", errors.New("the old text occurs more than once; include more of the text around it")
	}
	out := string(data[:at]) + *args.New + string(data[at+len(old):])
	if err := root.WriteFile(path, []byte(out), 0o644); err != nil {
		return "", err
	}
	return "edited", nil
}

// relative turns an absolute path into one relative to dir; os.Root then
// refuses anything that leaves dir.
func relative(dir, path string) string {
	if filepath.IsAbs(path) {
		if rel, err := filepath.Rel(dir, path); err == nil {
			return rel
		}
	}
	return path
}

// bashEnv keeps our environment, which may hold tokens, away from commands the
// model writes. AGENTH_PASS_ENV names more variables to pass on.
func bashEnv() []string {
	pass := strings.Split("PATH,HOME,USER,LANG,TZ,TMPDIR,"+os.Getenv("AGENTH_PASS_ENV"), ",")
	env := []string{"CI=true", "DEBIAN_FRONTEND=noninteractive", "NO_COLOR=1"}
	for _, kv := range childEnv() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "LC_") || slices.Contains(pass, name) {
			env = append(env, kv)
		}
	}
	return env
}

// childEnv is the environment for MCP servers: ours, minus the model key.
func childEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "AGENTH_API_KEY=") {
			env = append(env, kv)
		}
	}
	return env
}

// tailBuffer keeps the last maxOutput bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	cut bool
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if extra := len(b.buf) - maxOutput; extra > 0 {
		b.buf = append(b.buf[:0], b.buf[extra:]...)
		b.cut = true
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := strings.ToValidUTF8(string(b.buf), "\uFFFD")
	if b.cut {
		s = "[earlier output cut]\n" + s
	}
	return s
}
