package tools

import (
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
	sum   string // of the content, once ctime alone has changed; "" if unknown
	// changes counts those seen, so that meta can go back without hiding one.
	changes int
}

// Fingerprint changes when any file in the directory does, whichever tool did it.
// It skips .git, which even "git status" writes to.
// It reads a file only if its ctime is all that changed: then a command has set
// the old mtime again, as "cp -p" does, or the content is still the same, as
// after a chmod. The first such change always counts, as the old content is gone.
func (s *Set) Fingerprint() string {
	files := map[string]fileState{}
	h := sha256.New()
	_ = fs.WalkDir(s.root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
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
		if old, ok := s.files[path]; ok {
			now.sum, now.changes = old.sum, old.changes
			switch {
			case old.meta != now.meta:
				now.sum = ""
				now.changes++
			case old.ctime != now.ctime && info.Mode().IsRegular():
				if now.sum = contentSum(s.root, path); now.sum == "" || now.sum != old.sum {
					now.changes++
				}
			}
		}
		files[path] = now
		fmt.Fprintf(h, "%q %s %d\n", path, now.meta, now.changes)
		return nil
	})
	s.files = files
	return string(h.Sum(nil))
}

// contentSum returns "" for a file it cannot read.
func contentSum(root *os.Root, path string) string {
	f, _, err := openRegular(root, path, os.O_RDONLY)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return string(h.Sum(nil))
}
