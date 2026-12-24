package tools

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
)

// fileState is what a fingerprint knows of a file.
type fileState struct {
	meta  string
	ctime int64
	sum   string // of the content, once the file has changed; "" if unknown
	// changes counts those seen, so that meta can go back without hiding one.
	changes int
}

// Fingerprint changes when any file in the directory does, whichever tool did it.
// It skips .git, which even "git status" writes to.
// It reads only files whose ctime has changed. So it sees an edit that sets the old
// mtime again, as "cp -p" does. It is "" if ctx ends first.
// shortcut: a chmod that changes nothing counts once per file, as the old content
// is not known. Read every file the first time if that matters more than the
// wait, which can be minutes with large files.
func (s *Set) Fingerprint(ctx context.Context) string {
	files := map[string]fileState{}
	h := sha256.New()
	_ = fs.WalkDir(s.root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return fs.SkipAll
		}
		if err != nil {
			return nil // unreadable, so it looks the same each time
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		if d.Name() == ".git" { // a file, in a linked worktree
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		now := fileState{meta: fmt.Sprint(info.Mode(), info.Size(), info.ModTime().UnixNano()), ctime: ctime(info)}
		old, known := s.files[path]
		now.sum, now.changes = old.sum, old.changes
		regular := info.Mode().IsRegular()
		if known && (old.meta != now.meta || regular && old.ctime != now.ctime) {
			now.sum = ""
			if regular {
				now.sum = contentSum(ctx, s.root, path)
			}
			if old.meta != now.meta || now.sum == "" || now.sum != old.sum {
				now.changes++
			}
		}
		files[path] = now
		fmt.Fprintf(h, "%q %s %d\n", path, now.meta, now.changes)
		return nil
	})
	if ctx.Err() != nil {
		return ""
	}
	s.files = files
	return string(h.Sum(nil))
}

// contentSum returns "" for a file it cannot read.
func contentSum(ctx context.Context, root *os.Root, path string) string {
	f, _, err := openRegular(root, path, os.O_RDONLY)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	defer context.AfterFunc(ctx, func() { _ = f.Close() })() // ends the read
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return string(h.Sum(nil))
}
