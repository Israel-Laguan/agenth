package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

// builtinTools runs bash in box, or directly when box is nil. What bash leaves
// running goes into left.
func builtinTools(root *os.Root, dir string, box *sandbox, left *groups) []Tool {
	servers := " To start a server, add & and send its output to a file; it runs until the session ends."
	if box != nil {
		servers = " Whatever it starts in the background ends with it."
	}
	return []Tool{
		{
			Name:        "bash",
			Title:       "bash",
			Description: "Run a bash command in the working directory. Returns stdout and stderr together; only the last 30000 bytes are kept." + servers,
			Schema: object([]string{"command"}, map[string]any{
				"command":         prop("string", "The command to run"),
				"timeout_seconds": prop("integer", "Kill the command after this long (default 120, max 1800)"),
			}),
			Kind: acp.ToolKindExecute,
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				return runBash(ctx, dir, box, left, args)
			},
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

// groups are the process groups of commands that left something running.
type groups struct {
	kills []func()
	mark  string // for the reaper, which finds those that left their group
}

func (g *groups) kill() error {
	for _, kill := range g.kills {
		kill()
	}
	g.kills = nil
	return nil
}

// holdGroup returns how to kill a process group later, or nil if it cannot be
// held, mostly because it has ended.
// Until then no other group can get its number: a child that has ended, but is
// not waited for, stays a member.
func holdGroup(id int) (kill func()) {
	child := exec.Command("bash", "-c", ":")
	child.Dir = "/"
	child.Env = []string{"PATH=" + os.Getenv("PATH")}
	// Only a group of our own terminal session can be joined.
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: id}
	if child.Start() != nil {
		return nil
	}
	return func() {
		_ = syscall.Kill(-id, syscall.SIGKILL)
		_ = child.Wait()
	}
}

const stillRuns = "\n[something this command started may still be running; it is stopped when the session ends]"

var lastPipe = regexp.MustCompile(`\|&?\s*(?:head|tail|tee|cat)\b[^|\\;\n]*[\s;]*$`)

// showsOnly reports whether command ends in a pipe that would hide a failure
// before it, and not in one within quotes. A quote that is open there but never
// closed is only an apostrophe, in a comment or a here-document.
// shortcut: this is no shell parser, so rare scripts are judged wrongly, such
// as one with an escaped apostrophe in a $'string'; use one when that matters.
func showsOnly(command string) bool {
	at := lastPipe.FindStringIndex(command)
	if at == nil {
		return false
	}
	var quote byte
	for i := 0; i < at[0]; i++ {
		switch c := command[i]; {
		case c == '\\' && quote != '\'':
			i++
		case c == quote:
			quote = 0
		case quote == 0 && (c == '\'' || c == '"'):
			quote = c
		}
	}
	return quote == 0 || strings.IndexByte(command[at[0]:], quote) < 0
}

// firstFailure ends a script like its last pipe's first failed part. 141 is
// how a program ends when head has read enough. $? is there for a pipe after "!".
const firstFailure = `
for s in "${PIPESTATUS[@]}" $?; do [ $s = 0 ] || [ $s = 141 ] || exit $s; done`

func runBash(ctx context.Context, dir string, box *sandbox, left *groups, raw json.RawMessage) (string, error) {
	var args struct {
		Command string      `json:"command"`
		Timeout json.Number `json:"timeout_seconds"` // models also send "30" and 30.0
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", fmt.Errorf("%w: %w", errBadArgs, err)
	}
	if strings.TrimSpace(args.Command) == "" {
		return "", fmt.Errorf("%w: command is required", errBadArgs)
	}
	if showsOnly(args.Command) {
		args.Command += firstFailure
	}
	timeout := defaultTimeout
	if seconds, _ := args.Timeout.Float64(); seconds > 0 {
		timeout = time.Duration(min(seconds, maxTimeout.Seconds()) * float64(time.Second))
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", args.Command)
	if box != nil {
		cmd = box.command(ctx, args.Command)
	}
	cmd.Dir = dir
	cmd.Env = append(bashEnv(), left.mark)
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
	if ctx.Err() != nil || cmd.Process == nil {
		return out.String(), err
	}
	note := ""
	if syscall.Kill(-cmd.Process.Pid, 0) == nil {
		if kill := holdGroup(cmd.Process.Pid); kill != nil {
			left.kills = append(left.kills, kill)
			note = stillRuns
		} else if syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) == nil { // later the number may not be its own
			note = "\n[something this command started was stopped, as agenth could not keep track of it]"
		}
	}
	if errors.Is(err, exec.ErrWaitDelay) { // bash succeeded, but its output is still held open
		err = nil
		if note == "" {
			note = stillRuns
		}
	}
	return out.String() + note, err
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
	if args.Old == *args.New {
		return "", errors.New("old and new are the same, so nothing would change")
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

// fingerprint changes when any file under root does, whichever tool did it.
// It skips .git, which even "git status" writes to.
func fingerprint(root *os.Root) string {
	h := sha256.New()
	_ = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable, so it looks the same each time
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		if info, err := d.Info(); err == nil {
			fmt.Fprintf(h, "%q %v %d %d\n", path, info.Mode(), info.Size(), info.ModTime().UnixNano())
		}
		return nil
	})
	return string(h.Sum(nil))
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
