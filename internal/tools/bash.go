package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maxOutput      = 30_000
	defaultTimeout = 2 * time.Minute
	maxTimeout     = 30 * time.Minute
)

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
	if err := decode(raw, &args); err != nil && args.Command != "" {
		return "", fmt.Errorf("the command did not run: %w", err) // a failure, as it may be the final test
	} else if err != nil {
		return "", fmt.Errorf("%w: %w", ErrBadArgs, err)
	}
	if strings.TrimSpace(args.Command) == "" {
		return "", fmt.Errorf("%w: command is required", ErrBadArgs)
	}
	if showsOnly(args.Command) {
		args.Command += firstFailure
	}
	timeout := defaultTimeout
	if seconds, _ := args.Timeout.Float64(); seconds > 0 {
		timeout = time.Duration(min(seconds, maxTimeout.Seconds()) * float64(time.Second))
	}
	ctx, cancel := context.WithTimeoutCause(ctx, timeout, fmt.Errorf("killed after %s", timeout))
	defer cancel()
	argv := limited(args.Command)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if box != nil {
		cmd = box.command(ctx, argv...)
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
		err = context.Cause(ctx) // the run can end first, by its time budget
	}
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		err = explainLimit(err, out.String())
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
