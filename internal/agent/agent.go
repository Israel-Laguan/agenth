// Package agent is a minimal tool-calling agent: a chat loop over an
// OpenAI-compatible model, a few built-in tools, and MCP servers.
package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	acp "github.com/coder/acp-go-sdk"
)

const (
	maxTurns = 100
	maxSame  = 3 // identical turns in a row before the run counts as stuck

	// Turns in a row in which every tool call failed. A successful call, such
	// as an edit between two failing test runs, starts the count again.
	failuresToNudge = 5
	failuresToStop  = 10

	// bytesPerToken is low on purpose: English and code average nearer 4.
	bytesPerToken = 3
	trimmedResult = "[old result removed to save space; run the tool again if needed]"
)

var (
	// ErrMaxTurns means the model was still calling tools after maxTurns turns.
	ErrMaxTurns = fmt.Errorf("stopped after %d turns", maxTurns)
	// ErrStuck means the model kept making the same calls and getting the same results.
	ErrStuck = fmt.Errorf("stopped: the same tool calls gave the same results %d times in a row", maxSame)
	// ErrFailing means the model kept making calls that failed.
	ErrFailing = fmt.Errorf("stopped: every tool call failed for %d turns in a row", failuresToStop)
	// ErrNoAnswer means the model stopped without saying anything, even when asked again.
	ErrNoAnswer = errors.New("the model gave an empty answer")
	// ErrCommandFailed means the model finished although its last command failed.
	ErrCommandFailed = errors.New("the last command failed, so the work is not verified")
	// ErrNoChange means the model finished without changing a file, with Options.RequireChange.
	ErrNoChange = errors.New("no file was changed")
	// ErrMaxTokens means the model's reply was cut at its output token limit.
	ErrMaxTokens = errors.New("model reply was cut at its token limit")
	// ErrRefused means the API's content filter stopped the reply. The session forgets the prompt.
	ErrRefused = errors.New("the model API's content filter stopped the reply")
)

// Version is set by the release build.
var Version = "dev"

const systemPrompt = `You are an autonomous agent working in the directory %s.
Complete the user's task with the tools you have, and check your work.
%sWhen you are done, reply with a short summary of the result.`

const unattended = "Nobody can answer questions while you work, so make reasonable choices yourself.\n"

const commandFailed = `Your last command failed, so the work is not verified. ` +
	`Fix the problem and check again. If the failure is expected or cannot be fixed, say why. ` +
	`Then reply with the full summary of the result.`

const emptyAnswer = `Your reply was empty. Continue the task, or if it is done, reply with a short summary of the result.`

// emptyReply stands in for an empty reply in the history, as some APIs reject one.
const emptyReply = "(empty reply)"

const nothingChanged = `No file in the working directory has changed, but this task needs a change. ` +
	`Make it now, or say why it cannot be made. Then reply with the full summary of the result.`

const cutCall = `error: your reply was cut at its output token limit, so none of its tool calls ran. ` +
	`Make smaller calls, for example write a long file in several parts.`

const keepsFailing = "\n\n[Every tool call has failed for several turns. Stop and find the cause, then try a different approach.]"

var errNotAllowed = errors.New("permission denied")

// Tool is one function the model can call.
type Tool struct {
	Name        string
	Title       string // the name to show, with an MCP tool's own spelling
	Description string
	Schema      any
	Kind        acp.ToolKind
	Run         func(ctx context.Context, args json.RawMessage) (string, error)
}

// Observer follows a run. The zero value ignores everything and allows every tool.
type Observer struct {
	Text      func(string)
	ToolStart func(id string, t Tool, args json.RawMessage)
	ToolEnd   func(id, output string, failed bool)
	Allow     func(ctx context.Context, id string, t Tool, args json.RawMessage) (bool, error)
}

// Session is one conversation in one directory. It is not safe for concurrent runs.
type Session struct {
	Turns, Tokens             int
	InputTokens, OutputTokens int

	llm        LLM
	root       *os.Root
	tools      []Tool
	messages   []message
	bashFailed bool // the last command that ran failed
	closers    []func() error

	requireChange bool
}

// Options sets up a session.
type Options struct {
	Dir     string
	Servers []acp.McpServer
	Sandbox bool // run bash in bubblewrap
	Net     bool // give the sandbox network access

	Attended      bool // a parent drives the session and may offer a way to ask questions
	RequireChange bool // a run that changes no file in Dir fails with ErrNoChange
}

// NewSession opens the directory and connects the MCP servers. The caller must Close it.
func NewSession(ctx context.Context, llm LLM, opts Options) (*Session, error) {
	dir, err := filepath.Abs(opts.Dir)
	if err != nil {
		return nil, err
	}
	if opts.Sandbox { // bubblewrap mounts dir at its real path
		if dir, err = filepath.EvalSymlinks(dir); err != nil {
			return nil, err
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	alone := unattended
	if opts.Attended {
		alone = ""
	}
	system := fmt.Sprintf(systemPrompt, dir, alone)
	switch text, err := readText(root, "AGENTS.md"); {
	case err == nil:
		system += "\n\nInstructions from the project's AGENTS.md:\n\n" + text
	case !errors.Is(err, os.ErrNotExist):
		_ = root.Close()
		return nil, fmt.Errorf("AGENTS.md: %w", err)
	}
	var box *sandbox
	if opts.Sandbox {
		if box, err = newSandbox(ctx, dir, opts.Net); err != nil {
			_ = root.Close()
			return nil, err
		}
	}
	s := &Session{
		llm:      llm,
		root:     root,
		tools:    builtinTools(root, dir, box),
		messages: []message{{Role: "system", Content: &system}},
		closers:  []func() error{root.Close},

		requireChange: opts.RequireChange,
	}
	if box != nil {
		s.closers = append(s.closers, box.close)
	}
	for _, server := range opts.Servers {
		if err := s.addMCP(ctx, dir, server); err != nil {
			_ = s.Close()
			return nil, err
		}
	}
	return s, nil
}

// Close stops the MCP servers and removes the sandbox.
func (s *Session) Close() error {
	var errs []error
	for _, c := range s.closers {
		errs = append(errs, c())
	}
	return errors.Join(errs...)
}

// Run works on prompt until the model stops calling tools, and returns its last reply.
// The reply can come with an error that says why the work does not count as done.
func (s *Session) Run(ctx context.Context, prompt string, obs Observer) (string, error) {
	start := len(s.messages)
	s.messages = append(s.messages, message{Role: "user", Content: &prompt})
	var last string // the previous turn's calls and results
	same := 1
	failures := 0
	reminded := map[error]bool{}
	s.bashFailed = false
	before := ""
	if s.requireChange {
		before = fingerprint(s.root)
	}
	for range maxTurns {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		s.trim()
		out, err := s.llm.complete(ctx, s.messages, s.tools)
		if err != nil {
			return "", err
		}
		s.Turns++
		s.Tokens += out.Usage.TotalTokens
		s.InputTokens += out.Usage.PromptTokens
		s.OutputTokens += out.Usage.CompletionTokens
		reply := out.Choices[0].Message
		reply.Role = "assistant"
		text := ""
		if reply.Content != nil {
			text = *reply.Content
		}
		if len(reply.ToolCalls) == 0 && strings.TrimSpace(text) == "" {
			reply.parts = nil // without text they are only thinking
			for _, r := range []*string{reply.ReasoningContent, reply.Reasoning} {
				if r != nil && strings.TrimSpace(text) == "" {
					text = *r // where some models put their answer
				}
			}
		}
		if text != "" && obs.Text != nil {
			obs.Text(text)
		}
		if out.Choices[0].FinishReason == "content_filter" {
			s.messages = s.messages[:start] // ACP asks for this, and the filter would stop it again
			return text, ErrRefused
		}
		if len(reply.ToolCalls) == 0 {
			reply.Content = &text
			if strings.TrimSpace(text) == "" {
				stored := emptyReply
				reply.Content = &stored
			}
			s.messages = append(s.messages, reply)
			if out.Choices[0].cut() {
				return text, ErrMaxTokens
			}
			var reminder string
			var problem error
			switch {
			case strings.TrimSpace(text) == "":
				reminder, problem = emptyAnswer, ErrNoAnswer
			case s.bashFailed:
				reminder, problem = commandFailed, ErrCommandFailed
			case s.requireChange && fingerprint(s.root) == before:
				reminder, problem = nothingChanged, ErrNoChange
			}
			if problem == nil || reminded[problem] {
				return text, problem
			}
			reminded[problem] = true
			s.messages = append(s.messages, message{Role: "user", Content: &reminder})
			continue
		}
		s.messages = append(s.messages, reply)
		// Every call gets a result, even after a cancel: the API rejects a
		// history with unanswered calls, and the session may go on.
		var turn strings.Builder
		allFailed := true
		cut := s.llm.cut(out)
		for i, call := range reply.ToolCalls {
			result, failed := cutCall, true
			if !cut {
				result, failed = s.call(ctx, call, obs)
			}
			allFailed = allFailed && failed
			if !json.Valid([]byte(call.Function.Arguments)) {
				reply.ToolCalls[i].Function.Arguments = "{}" // some APIs reject bad JSON in history
			}
			s.messages = append(s.messages, message{Role: "tool", ToolCallID: call.ID, Content: &result})
			fmt.Fprintf(&turn, "%q %q %q\n", call.Function.Name, call.Function.Arguments, result)
		}
		if turn.String() != last {
			last, same = turn.String(), 1
		} else if same++; same == maxSame {
			return "", ErrStuck
		}
		if !allFailed {
			failures = 0
			continue
		}
		switch failures++; failures {
		case failuresToNudge:
			// Part of the result, as some APIs reject a user message after a tool's.
			nudged := *s.messages[len(s.messages)-1].Content + keepsFailing
			s.messages[len(s.messages)-1].Content = &nudged
		case failuresToStop:
			return "", ErrFailing
		}
	}
	return "", ErrMaxTurns
}

// fingerprint changes when any file under root does, whichever tool did it.
// It skips .git, which even "git status" writes to.
func fingerprint(root *os.Root) string {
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

// trim replaces the oldest tool results when the history outgrows the limit.
// It goes well below the limit, so it does not run again on every turn.
// shortcut: only tool results shrink, so a very long run can still outgrow the
// model; summarize old turns when tasks hit that.
func (s *Session) trim() {
	limit := s.llm.ContextTokens * bytesPerToken
	size := jsonSize(toolDefs(s.tools))
	latest := 0 // the latest turn starts at the last assistant message
	for i, m := range s.messages {
		size += jsonSize(m)
		if m.Role == "assistant" {
			latest = i
		}
	}
	if limit <= 0 || size <= limit {
		return
	}
	for i := range s.messages[:latest] {
		m := &s.messages[i]
		if m.Role != "tool" || len(*m.Content) <= len(trimmedResult) {
			continue
		}
		size -= jsonSize(m)
		text := trimmedResult
		m.Content = &text
		size += jsonSize(m)
		if size <= limit*3/4 {
			return
		}
	}
}

func jsonSize(v any) int {
	data, _ := json.Marshal(v) // everything here was already sent as JSON
	return len(data)
}

func (s *Session) call(ctx context.Context, call toolCall, obs Observer) (result string, failed bool) {
	args := json.RawMessage(call.Function.Arguments)
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	if !json.Valid(args) {
		return "error: arguments are not valid JSON", true
	}
	for _, t := range s.tools {
		if t.Name != call.Function.Name {
			continue
		}
		if obs.ToolStart != nil {
			obs.ToolStart(call.ID, t, args)
		}
		out, err := runTool(ctx, call.ID, t, args, obs)
		if t.Name == "bash" && !errors.Is(err, errNotAllowed) {
			s.bashFailed = err != nil
		}
		if err != nil {
			out = fmt.Sprintf("%s\nerror: %v", out, err)
		}
		if obs.ToolEnd != nil {
			obs.ToolEnd(call.ID, out, err != nil)
		}
		return out, err != nil
	}
	return "error: unknown tool " + call.Function.Name, true
}

func runTool(ctx context.Context, id string, t Tool, args json.RawMessage, obs Observer) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if obs.Allow != nil {
		ok, err := obs.Allow(ctx, id, t, args)
		if err != nil {
			return "", fmt.Errorf("%w: %v", errNotAllowed, err)
		}
		if !ok {
			return "", errNotAllowed
		}
	}
	return t.Run(ctx, args)
}
