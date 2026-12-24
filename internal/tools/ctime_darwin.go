package tools

import (
	"os"
	"syscall"
)

// ctime is when the file or its metadata last changed. No command can set it.
func ctime(info os.FileInfo) int64 {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return stat.Ctimespec.Nano()
	}
	return 0
}
