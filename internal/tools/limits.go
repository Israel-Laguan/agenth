package tools

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// The limits stop accidents, not an attacker: a command may raise them.
// shortcut: memory is per process, so many together can still use it all; use a
// cgroup when that matters. Changed in tests.
var (
	maxMemory      = 4 << 20 // in KiB
	spareProcesses = 4096
)

// limitScript runs $1 with at most $2 KiB of memory for each process, and $3
// processes and threads. It never raises a limit that is already there.
//
// Not "ulimit -v": it counts address space that is only reserved, so Java does
// not start with 4 GiB, and WebAssembly fails in Node.
const limitScript = `limit() {
	local now=$(ulimit -S"$1")
	[ "$now" != unlimited ] && [ "$now" -le "$2" ] || ulimit -S"$1" "$2"
} 2>/dev/null
limit d "$2"; limit u "$3"
exec bash -c "$1"`

func limited(command string) []string {
	// The system counts all threads of the user, not only those of the command,
	// and also those outside a container. loadavg has the threads of all users,
	// which only makes the limit higher: "0.52 0.58 0.59 2/1087 12345".
	threads := 0
	load, _ := os.ReadFile("/proc/loadavg") // not there on macOS
	if _, total, ok := strings.Cut(string(load), "/"); ok {
		_, _ = fmt.Sscan(total, &threads)
	}
	return []string{"bash", "-c", limitScript, "bash", command, strconv.Itoa(maxMemory), strconv.Itoa(threads + spareProcesses)}
}

var (
	noMemory  = regexp.MustCompile(`(?i)cannot allocate (memory|\d+ bytes)|out of memory|insufficient memory|\bMemoryError\b|\bbad_alloc\b|\bENOMEM\b`)
	noProcess = regexp.MustCompile(`(?i)(fork|thread|spawn|clone)[^\n]*(resource temporarily unavailable|\bEAGAIN\b|errno=11\b)|` +
		`unable to create native thread|can't start new thread|uv_thread_create|BlockingIOError: \[Errno 11\]`)
)

// explainLimit adds to err what the output of a failed command says about the
// limits. Many programs only say that something failed, or nothing.
func explainLimit(err error, output string) error {
	output = strings.ReplaceAll(output, "heap out of memory", "") // Node's own limit
	// No numbers that change: the same failure must look the same each time.
	if noProcess.MatchString(output) {
		return fmt.Errorf("%w; it may have hit the limit on processes. If it needs more, start the command with \"ulimit -Su hard;\"", err)
	}
	if noMemory.MatchString(output) {
		return fmt.Errorf("%w; it may have hit the memory limit of %d MiB per process. If it needs more, start the command with \"ulimit -Sd hard;\"", err, maxMemory>>10)
	}
	return err
}
