// Package agent is a minimal tool-calling agent: a chat loop over an
// OpenAI-compatible model, a few built-in tools, and MCP servers.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	acp "github.com/coder/acp-go-sdk"
)

const (
	maxTurns = 100
	maxSame  = 3 // identical turns in a row before the run counts as stuck

	// bytesPerToken is low on purpose: English and code average nearer 4.
	bytesPerToken = 3
	trimmedResult = "[old result removed to save space; run the tool again if needed]"
)

var (
	// ErrMaxTurns means the model was still calling tools after maxTurns turns.
	ErrMaxTurns = fmt.Errorf("stopped after %d turns", maxTurns)
	// ErrStuck means the model kept making the same calls and getting the same results.
	ErrStuck = fmt.Errorf("stopped: the same tool calls gave the same results %d times in a row", maxSame)
	// ErrMaxTokens means the model's reply was cut at its output token limit.
	ErrMaxTokens = errors.New("model reply was cut at its token limit")
)

const systemPrompt = `You are an autonomous agent working in the directory %s.
Complete the user's task with the tools you have, and check your work.
Nobody can answer questions while you work, so make reasonable choices yourself.
When you are done, reply with a short summary of the result.`

const commandFailed = `Your last command failed, so the work is not verified. ` +
	`Fix the problem and check again. If the failure is expected or cannot be fixed, say why. ` +
	`Then reply with the full summary of the result.`

var errNotAllowed = errors.New("permission denied")

// Tool is one function the model can call.
type Tool struct {
	Name        string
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
	Turns, Tokens int

	llm        LLM
	tools      []Tool
	messages   []message
	bashFailed bool // the last command that ran failed
	closers    []func() error
}

// Options sets up a session.
type Options struct {
	Dir     string
	Servers []acp.McpServer
	Sandbox bool // run bash in bubblewrap
	Net     bool // give the sandbox network access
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
	system := fmt.Sprintf(systemPrompt, dir)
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
		tools:    builtinTools(root, dir, box),
		messages: []message{{Role: "system", Content: &system}},
		closers:  []func() error{root.Close},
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
func (s *Session) Run(ctx context.Context, prompt string, obs Observer) (string, error) {
	s.messages = append(s.messages, message{Role: "user", Content: &prompt})
	var last string // the previous turn's calls and results
	same := 1
	reminded := false
	s.bashFailed = false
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
		reply := out.Choices[0].Message
		reply.Role = "assistant"
		text := ""
		if reply.Content != nil {
			text = *reply.Content
		}
		if text != "" && obs.Text != nil {
			obs.Text(text)
		}
		if len(reply.ToolCalls) == 0 {
			reply.Content = &text
			s.messages = append(s.messages, reply)
			if out.Choices[0].FinishReason == "length" {
				return text, ErrMaxTokens
			}
			if s.bashFailed && !reminded {
				reminded = true
				reminder := commandFailed
				s.messages = append(s.messages, message{Role: "user", Content: &reminder})
				continue
			}
			return text, nil
		}
		s.messages = append(s.messages, reply)
		// Every call gets a result, even after a cancel: the API rejects a
		// history with unanswered calls, and the session may go on.
		var turn strings.Builder
		for i, call := range reply.ToolCalls {
			result := s.call(ctx, call, obs)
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
	}
	return "", ErrMaxTurns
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

func (s *Session) call(ctx context.Context, call toolCall, obs Observer) string {
	args := json.RawMessage(call.Function.Arguments)
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	if !json.Valid(args) {
		return "error: arguments are not valid JSON"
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
		return out
	}
	return "error: unknown tool " + call.Function.Name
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
