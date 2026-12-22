package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// sandbox runs commands in bubblewrap: the disk is read-only except for dir
// and a private /tmp, and there is no network unless net is set.
type sandbox struct {
	dir, tmp string
	net      bool
}

// newSandbox fails if commands cannot run in the sandbox on this machine.
func newSandbox(ctx context.Context, dir string, net bool) (*sandbox, error) {
	if dir == "/" {
		return nil, errors.New("sandbox: the working directory cannot be /, that would make the whole disk writable")
	}
	tmp, err := os.MkdirTemp("", "agenth-")
	if err != nil {
		return nil, err
	}
	b := &sandbox{dir: dir, tmp: tmp, net: net}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if out, err := b.command(ctx, "true").CombinedOutput(); err != nil {
		_ = b.close()
		reason := strings.TrimSpace(err.Error() + " " + string(out))
		return nil, fmt.Errorf("sandbox unavailable: %s; use -no-sandbox to run without it", reason)
	}
	return b, nil
}

func (b *sandbox) command(ctx context.Context, script string) *exec.Cmd {
	args := []string{
		"--unshare-all", "--die-with-parent", "--new-session",
		"--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc",
		"--tmpfs", "/run", // hides sockets such as Docker's, which would be a way out
		"--bind", b.tmp, "/tmp",
		"--setenv", "TMPDIR", "/tmp", "--setenv", "XDG_CACHE_HOME", "/tmp/cache",
	}
	if b.net {
		args = append(args, "--share-net",
			// The usual download caches are in the read-only home.
			"--setenv", "GOMODCACHE", "/tmp/cache/gomod",
			"--setenv", "npm_config_cache", "/tmp/cache/npm",
			"--setenv", "CARGO_HOME", "/tmp/cache/cargo")
		// DNS settings are often a link into /run.
		if conf, err := filepath.EvalSymlinks("/etc/resolv.conf"); err == nil && strings.HasPrefix(conf, "/run/") {
			args = append(args, "--ro-bind", conf, conf)
		}
	}
	args = append(args, "--bind", b.dir, b.dir)
	// Hides the API keys. After the bind of dir, which may hold the file.
	if path, err := configPath(); err == nil {
		if path, err = filepath.EvalSymlinks(path); err == nil {
			args = append(args, "--ro-bind", "/dev/null", path)
		}
	}
	args = append(args, "--chdir", b.dir, "--", "bash", "-c", script)
	return exec.CommandContext(ctx, "bwrap", args...)
}

func (b *sandbox) close() error {
	// Go's module cache has read-only directories, which RemoveAll cannot empty.
	_ = filepath.WalkDir(b.tmp, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	return os.RemoveAll(b.tmp)
}
