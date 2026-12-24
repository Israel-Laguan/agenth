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

// checkRegular refuses pipes and devices, which could block forever when opened.
func checkRegular(root *os.Root, path string) error {
	info, err := root.Stat(path)
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	return err
}

// ReadText returns up to maxOutput bytes of a file.
func ReadText(root *os.Root, path string) (string, error) {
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
