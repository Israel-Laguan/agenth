package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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

func builtinTools(root *os.Root, dir string) []Tool {
	return []Tool{
		{
			Name:        "bash",
			Description: "Run a bash command in the working directory. Returns stdout and stderr together; only the last 30000 bytes are kept.",
			Schema: object([]string{"command"}, map[string]any{
				"command":         prop("string", "The command to run"),
				"timeout_seconds": prop("integer", "Kill the command after this long (default 120, max 1800)"),
			}),
			Kind: acp.ToolKindExecute,
			Run:  func(ctx context.Context, args json.RawMessage) (string, error) { return runBash(ctx, dir, args) },
		},
		{
			Name:        "read_file",
			Description: "Read a text file in the working directory. Only the first 30000 bytes are returned; use bash for other ranges.",
			Schema:      object([]string{"path"}, map[string]any{"path": prop("string", "File path")}),
			Kind:        acp.ToolKindRead,
			Run:         func(_ context.Context, args json.RawMessage) (string, error) { return readFile(root, dir, args) },
		},
		{
			Name:        "write_file",
			Description: "Create or overwrite a file in the working directory. Creates parent directories.",
			Schema: object([]string{"path", "content"}, map[string]any{
				"path": prop("string", "File path"), "content": prop("string", "The whole new file content"),
			}),
			Kind: acp.ToolKindEdit,
			Run:  func(_ context.Context, args json.RawMessage) (string, error) { return writeFile(root, dir, args) },
		},
	}
}

func object(required []string, props map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": props, "required": required}
}

func prop(kind, description string) map[string]any {
	return map[string]any{"type": kind, "description": description}
}

func runBash(ctx context.Context, dir string, raw json.RawMessage) (string, error) {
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
	cmd.Dir = dir
	cmd.Env = childEnv()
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
	f, err := root.Open(relative(dir, args.Path))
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
	if err := root.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := root.WriteFile(path, []byte(*args.Content), 0o644); err != nil {
		return "", err
	}
	return fmt.Sprintf("wrote %d bytes", len(*args.Content)), nil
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

// childEnv is the environment for commands and MCP servers: ours, minus the model key.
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
