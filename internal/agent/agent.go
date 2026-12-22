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

	acp "github.com/coder/acp-go-sdk"
)

const maxTurns = 100

var (
	// ErrMaxTurns means the model was still calling tools after maxTurns turns.
	ErrMaxTurns = fmt.Errorf("stopped after %d turns", maxTurns)
	// ErrMaxTokens means the model's reply was cut at its output token limit.
	ErrMaxTokens = errors.New("model reply was cut at its token limit")
)

const systemPrompt = `You are an autonomous agent working in the directory %s.
Complete the user's task with the tools you have, and check your work.
Nobody can answer questions while you work, so make reasonable choices yourself.
When you are done, reply with a short summary of the result.`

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

	llm      LLM
	tools    []Tool
	messages []message
	closers  []func() error
}

// NewSession opens dir and connects the MCP servers. The caller must Close it.
func NewSession(ctx context.Context, llm LLM, dir string, servers []acp.McpServer) (*Session, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	system := fmt.Sprintf(systemPrompt, dir)
	s := &Session{
		llm:      llm,
		tools:    builtinTools(root, dir),
		messages: []message{{Role: "system", Content: &system}},
		closers:  []func() error{root.Close},
	}
	for _, server := range servers {
		if err := s.addMCP(ctx, dir, server); err != nil {
			_ = s.Close()
			return nil, err
		}
	}
	return s, nil
}

// Close stops the MCP servers.
func (s *Session) Close() error {
	var errs []error
	for _, c := range s.closers {
		errs = append(errs, c())
	}
	return errors.Join(errs...)
}

// Run works on prompt until the model stops calling tools, and returns its last reply.
// shortcut: history is never compacted, so a run ends with an API error once it
// outgrows the model's context; add compaction when tasks hit that.
func (s *Session) Run(ctx context.Context, prompt string, obs Observer) (string, error) {
	s.messages = append(s.messages, message{Role: "user", Content: &prompt})
	for range maxTurns {
		if err := ctx.Err(); err != nil {
			return "", err
		}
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
			return text, nil
		}
		s.messages = append(s.messages, reply)
		// Every call gets a result, even after a cancel: the API rejects a
		// history with unanswered calls, and the session may go on.
		for i, call := range reply.ToolCalls {
			result := s.call(ctx, call, obs)
			if !json.Valid([]byte(call.Function.Arguments)) {
				reply.ToolCalls[i].Function.Arguments = "{}" // some APIs reject bad JSON in history
			}
			s.messages = append(s.messages, message{Role: "tool", ToolCallID: call.ID, Content: &result})
		}
	}
	return "", ErrMaxTurns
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
			return "", fmt.Errorf("permission request: %w", err)
		}
		if !ok {
			return "", errors.New("permission denied")
		}
	}
	return t.Run(ctx, args)
}
