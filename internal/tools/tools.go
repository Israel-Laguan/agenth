// Package tools holds what a model can call: commands, files and MCP servers.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"

	acp "github.com/coder/acp-go-sdk"
)

// ErrBadArgs means the bash tool was called without a usable command.
var ErrBadArgs = errors.New("bad arguments")

// Tool is one function the model can call.
type Tool struct {
	Name        string
	Title       string // the name to show, with an MCP tool's own spelling
	Description string
	Schema      any
	Kind        acp.ToolKind
	Run         func(ctx context.Context, args json.RawMessage) (string, error)
}

// Options says which tools a Set has, and how commands run.
type Options struct {
	Servers []acp.McpServer
	Sandbox bool   // run bash in bubblewrap
	Net     bool   // give the sandbox network access
	KeyFile string // holds API keys, so the sandbox hides it; required for it, but need not exist
	Version string // of agenth, for the MCP servers
}

// Set is the tools of one session, with what they keep running.
type Set struct {
	List    []Tool
	version string
	closers []func() error
	root    *os.Root
	files   map[string]fileState // at the last Fingerprint
}

// New makes the built-in tools for root, which is open at dir, and connects the
// MCP servers. The caller must Close the Set, and then root.
func New(ctx context.Context, root *os.Root, dir string, opts Options) (*Set, error) {
	var box *sandbox
	var err error
	if opts.Sandbox {
		if box, err = newSandbox(ctx, dir, opts.KeyFile, opts.Net); err != nil {
			return nil, err
		}
	}
	mark, reapAll, err := startReaper()
	if err != nil {
		if box != nil {
			_ = box.close()
		}
		return nil, err
	}
	left := &groups{mark: mark}
	s := &Set{
		version: opts.Version,
		root:    root,
		List:    builtinTools(root, dir, box, left),
		closers: []func() error{reapAll, left.kill},
	}
	if box != nil {
		s.closers = append(s.closers, box.close)
	}
	for _, server := range opts.Servers {
		if err := s.addMCP(ctx, dir, mark, server); err != nil {
			_ = s.Close()
			return nil, err
		}
	}
	return s, nil
}

// Close stops the MCP servers and what commands left running, and removes the sandbox.
func (s *Set) Close() error {
	var errs []error
	for _, c := range slices.Backward(s.closers) { // MCP servers get to end by themselves
		errs = append(errs, c())
	}
	return errors.Join(errs...)
}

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

// decode reads the arguments of a call into args. An unknown one is an error: a
// command with a "workdir" would otherwise run in the wrong folder.
func decode(raw json.RawMessage, args any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(args)
}

func object(required []string, props map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

func prop(kind, description string) map[string]any {
	return map[string]any{"type": kind, "description": description}
}
