package tools

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func readFile(root *os.Root, dir string, raw json.RawMessage) (string, error) {
	var args struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", err
	}
	return ReadText(root, relative(dir, args.Path))
}

// maxEdit is how large a file edit_file takes, as it holds the file in memory.
const maxEdit = 10 << 20

// openRegular refuses pipes and devices. It looks at what it has opened, as a
// background command can swap the file, and never waits for a pipe's other end.
func openRegular(root *os.Root, path string, flag int) (*os.File, os.FileInfo, error) {
	notRegular := fmt.Errorf("%s is not a regular file", path)
	f, err := root.OpenFile(path, flag|syscall.O_NONBLOCK, 0o644)
	if errors.Is(err, syscall.ENXIO) { // a pipe that nobody reads, or a socket
		return nil, nil, notRegular
	}
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = notRegular
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

// overwrite replaces all that f holds.
func overwrite(f *os.File, text string) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err := f.WriteAt([]byte(text), 0)
	return err
}

// ReadText returns up to maxOutput bytes of a file.
func ReadText(root *os.Root, path string) (string, error) {
	f, _, err := openRegular(root, path, os.O_RDONLY)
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
	f, info, err := openRegular(root, path, os.O_WRONLY|os.O_CREATE)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	// read_file and bash cut their output at maxOutput, so the model has not seen
	// such a file whole and would delete the rest.
	if info.Size() > maxOutput {
		return "", errors.New("refused: the file is too large to have been read whole; change it with edit_file or bash")
	}
	if err := errors.Join(overwrite(f, *args.Content), f.Close()); err != nil {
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
	f, _, err := openRegular(root, path, os.O_RDWR)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxEdit+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxEdit {
		return "", errors.New("refused: the file is larger than 10 MB; change it with bash")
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
	if err := errors.Join(overwrite(f, out), f.Close()); err != nil {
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

// Fingerprint changes when any file under root does, whichever tool did it.
// It skips .git, which even "git status" writes to.
func Fingerprint(root *os.Root) string {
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
