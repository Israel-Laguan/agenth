package tools

import (
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// reap waits until its input closes, which also happens when agenth is killed,
// and then kills every process with the session's mark in its environment.
const reap = `trap '' HUP INT TERM
read -r _
for _ in {1..100}; do
	found=$(grep -lsz "^$1\$" /proc/[0-9]*/environ)
	[ -n "$found" ] || break
	for path in $found; do kill -9 "${path//[!0-9]/}" 2>/dev/null; done
	sleep 0.02
done
exit 0`

// startReaper returns the variable that marks a session's processes, and a
// function that kills them all.
// shortcut: a process that left its group and cleared its environment is
// missed, and without /proc (macOS) any that left its group; use a PID
// namespace or cgroup when that matters.
func startReaper() (mark string, stop func() error, err error) {
	mark = "AGENTH_SESSION=" + rand.Text()
	cmd := exec.Command("bash", "-c", reap, "agenth-reaper", mark)
	cmd.Dir = "/"
	// Apart from agenth's own group and environment, so it outlives both.
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		return "", nil, err
	}
	err = cmd.Start()
	if errors.Is(err, exec.ErrNotFound) { // then the bash tool starts nothing either
		return "", func() error { return nil }, nil
	}
	if err != nil {
		return "", nil, err
	}
	return mark, func() error {
		_ = in.Close()
		return cmd.Wait()
	}, nil
}
