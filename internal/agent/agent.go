// Package agent is a minimal tool-calling agent: a chat loop over an
// OpenAI-compatible model that calls tools until the task is done.
package agent

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/Israel-Laguan/agenth/internal/llm"
	"github.com/Israel-Laguan/agenth/internal/tools"
)

const (
	maxTurns = 100
	maxSame  = 3 // identical turns in a row before the run counts as stuck

	// Turns that only repeat earlier ones, less those that do something new.
	repeatsToNudge = 5
	repeatsToStop  = 10

	// Turns in a row in which every tool call failed. A successful call, such
	// as an edit between two failing test runs, starts the count again.
	failuresToNudge = 5
	failuresToStop  = 10

	// bytesPerToken is low on purpose: English and code average nearer 4.
	bytesPerToken = 3
	trimmedResult = "[old result removed to save space; run the tool again if needed]"
	cutResult     = "\n[middle of the result cut to save space]\n"
	minResult     = 500 // bytes to keep of each result when even the latest turn is too long
)

var (
	// ErrMaxTurns means the model was still calling tools after maxTurns turns.
	// It comes with the model's summary, if there is one.
	ErrMaxTurns = fmt.Errorf("stopped after %d turns", maxTurns)
	// ErrStuck means the model kept making the same calls and getting the same results.
	ErrStuck = fmt.Errorf("stopped: the same tool calls gave the same results %d times in a row", maxSame)
	// ErrRepeating means the model kept going back to calls it had made before.
	ErrRepeating = errors.New("stopped: the model kept repeating earlier tool calls that gave the same results")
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

const systemPrompt = `You are an autonomous agent working in the directory %s.
Complete the user's task with the tools you have, and check your work.
%sWhen you are done, reply with a short summary of the result. Do not call a tool in that reply.`

const unattended = "Nobody can answer questions while you work, so make reasonable choices yourself.\n"

const commandFailed = `Your last command failed, so the work is not verified. ` +
	`Fix the problem and check again. If the failure is expected or cannot be fixed, say why. ` +
	`Then reply with the full summary of the result.`

const emptyAnswer = `Your reply was empty. Continue the task, or if it is done, reply with a short summary of the result.`

// emptyReply stands in for an empty reply in the history, as some APIs reject one.
const emptyReply = "(empty reply)"

const nothingChanged = `No file in the working directory has changed, but this task needs a change. ` +
	`Make it now, or say why it cannot be made. Then reply with the full summary of the result.`

const forgotten = "[Your previous task in this session was stopped, and its messages were removed. Files it changed are still changed.]\n\n"

const cutCall = `error: your reply was cut at its output token limit, so none of its tool calls ran. ` +
	`Make smaller calls, for example write a long file in several parts.`

const outOfTurns = "\n\n[This run has used all its turns, so no more tools run. Do not call one. Reply now with a summary: what is done, what is left, and what to know to go on.]"

const keepsFailing = "\n\n[Every tool call has failed for several turns. Stop and find the cause, then try a different approach.]"

const keepsRepeating = "\n\n[You are repeating earlier calls that gave the same results. If the task is done, reply with the summary and do not call a tool.]"

// waits matches a command that waits, such as one that polls a slow build. It
// sees the JSON of the arguments, where a new line is "\n".
var waits = regexp.MustCompile(`sleep[\s(]+["'\\]*(\.?\d|\$)`)

// tests matches a command that runs tests, and duration what makes two runs of
// the same tests look different. Elsewhere a new duration can be progress.
var tests = regexp.MustCompile(`(?i)test|jest|spec|check`)
var duration = regexp.MustCompile(`\d+(\.\d+)?(ms|s)\b`)

var errNotAllowed = errors.New("permission denied")

// Observer follows a run. The zero value ignores everything and allows every tool.
type Observer struct {
	Text    func(string)
	Thought func(string)
	Retry   func(string) // the model API failed and is asked again
	// Asked follows each request to the model, failed or not, with its retries.
	Asked     func(took time.Duration, inputTokens, outputTokens int)
	ToolStart func(id string, t tools.Tool, args json.RawMessage)
	ToolRun   func(id string) // it was allowed
	ToolEnd   func(id, output string, failed bool)
	Allow     func(ctx context.Context, id string, t tools.Tool, args json.RawMessage) (bool, error)
}

// Session is one conversation in one directory. It is not safe for concurrent runs.
type Session struct {
	Turns, Tokens             int
	InputTokens, OutputTokens int

	client     llm.Client
	root       *os.Root
	tools      *tools.Set
	messages   []llm.Message
	bashFailed bool // the last command that ran failed
	forgot     bool // the last run was refused after it had used tools

	requireChange bool
}

// Options sets up a session.
type Options struct {
	Dir     string
	Servers []acp.McpServer
	Sandbox bool   // run bash in bubblewrap
	Net     bool   // give the sandbox network access
	KeyFile string // holds API keys, so the sandbox hides it; required for it, but need not exist
	Version string // of agenth, for the MCP servers

	Attended      bool // a parent drives the session and may offer a way to ask questions
	RequireChange bool // a run that changes no file in Dir fails with ErrNoChange
}

// NewSession opens the directory and connects the MCP servers. The caller must Close it.
func NewSession(ctx context.Context, client llm.Client, opts Options) (*Session, error) {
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
	switch text, err := tools.ReadText(root, "AGENTS.md"); {
	case err == nil:
		system += "\n\nInstructions from the project's AGENTS.md:\n\n" + text
	case !errors.Is(err, os.ErrNotExist):
		_ = root.Close()
		return nil, fmt.Errorf("AGENTS.md: %w", err)
	}
	set, err := tools.New(ctx, root, dir, tools.Options{
		Servers: opts.Servers, Version: opts.Version, Sandbox: opts.Sandbox, Net: opts.Net, KeyFile: opts.KeyFile,
	})
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	return &Session{
		client:   client,
		root:     root,
		tools:    set,
		messages: []llm.Message{{Role: "system", Content: &system}},

		requireChange: opts.RequireChange,
	}, nil
}

// Close stops the MCP servers and what commands left running, and removes the sandbox.
func (s *Session) Close() error {
	return errors.Join(s.tools.Close(), s.root.Close())
}

// Forgot reports whether the last run was refused after it had used tools.
func (s *Session) Forgot() bool { return s.forgot }

// Run works on prompt until the model stops calling tools, and returns its last reply.
// The reply can come with an error that says why the work does not count as done.
func (s *Session) Run(ctx context.Context, prompt string, obs Observer) (text string, err error) {
	if s.client.RunTime > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, s.client.RunTime, llm.ErrRunTime)
		defer cancel()
		defer func() { // whatever the deadline stopped says so in its own way
			if context.Cause(ctx) == llm.ErrRunTime && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, llm.ErrRunTime)) {
				err = llm.ErrRunTime
			}
		}()
	}
	start, startTokens := len(s.messages), s.Tokens
	forgot := s.forgot
	if s.forgot = false; forgot {
		prompt = forgotten + prompt
	}
	s.messages = append(s.messages, llm.Message{Role: "user", Content: &prompt})
	var last string // the previous turn's calls and results
	same := 1
	seen := map[string]bool{} // turns so far, as in last
	repeats := 0
	files := "" // the fingerprint at the last repeat
	failures := 0
	reminded := map[error]bool{}
	s.bashFailed = false
	before := ""
	if s.requireChange {
		before = s.tools.Fingerprint(ctx)
	}
	for range maxTurns {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if s.client.RunTokens > 0 && s.Tokens-startTokens >= s.client.RunTokens {
			return "", llm.ErrRunTokens
		}
		out, shrunk, err := s.ask(ctx, s.client, obs, startTokens)
		if shrunk {
			clear(seen) // the model may need the removed results again
		}
		if err != nil {
			return "", err
		}
		reply := out.Choices[0].Message
		for i := range reply.ToolCalls {
			if reply.ToolCalls[i].ID == "" {
				reply.ToolCalls[i].ID = rand.Text()[:9] // Mistral wants 9 characters
			}
		}
		text := show(&reply, out.Choices[0].Cut(), obs)
		if out.Choices[0].FinishReason == "content_filter" {
			s.forgot = forgot || slices.ContainsFunc(s.messages[start:], func(m llm.Message) bool { return m.Role == "tool" })
			s.messages = s.messages[:start] // ACP asks for this, and the filter would stop it again
			return text, ErrRefused
		}
		if len(reply.ToolCalls) == 0 {
			s.addAnswer(reply, text)
			if out.Choices[0].Cut() {
				return text, ErrMaxTokens
			}
			var reminder string
			var problem error
			switch {
			case strings.TrimSpace(text) == "":
				reminder, problem = emptyAnswer, ErrNoAnswer
			case s.bashFailed:
				reminder, problem = commandFailed, ErrCommandFailed
			case s.requireChange:
				switch s.tools.Fingerprint(ctx) {
				case "": // cut short, so it does not say whether anything changed
					return "", ctx.Err()
				case before:
					reminder, problem = nothingChanged, ErrNoChange
				}
			}
			if problem == nil || reminded[problem] {
				return text, problem
			}
			reminded[problem] = true
			s.messages = append(s.messages, llm.Message{Role: "user", Content: &reminder})
			continue
		}
		reply.Role = "assistant"
		s.messages = append(s.messages, reply)
		// Every call gets a result, even after a cancel: the API rejects a
		// history with unanswered calls, and the session may go on.
		var turn, untimed strings.Builder // untimed, two runs of the same tests look the same
		allFailed, waiting := true, false
		cut := s.client.Cut(out)
		for i, call := range reply.ToolCalls {
			result, failed := s.call(ctx, call, cut, obs)
			allFailed = allFailed && failed
			waiting = waiting || call.Function.Name == "bash" && waits.MatchString(string(call.Function.Arguments))
			if !json.Valid([]byte(call.Function.Arguments)) {
				reply.ToolCalls[i].Function.Arguments = "{}" // some APIs reject bad JSON in history
			}
			s.messages = append(s.messages, llm.Message{Role: "tool", ToolCallID: call.ID, Content: &result})
			fmt.Fprintf(&turn, "%q %q %q\n", call.Function.Name, call.Function.Arguments, result)
			timeless := result // a copy, as the model reads result itself
			if call.Function.Name == "bash" && tests.MatchString(string(call.Function.Arguments)) {
				timeless = duration.ReplaceAllString(result, "")
			}
			fmt.Fprintf(&untimed, "%q %q %q\n", call.Function.Name, call.Function.Arguments, timeless)
		}
		if err := ctx.Err(); err != nil {
			return "", err // it made the calls fail, so do not blame the model below
		}
		if turn.String() != last {
			last, same = turn.String(), 1
		} else if !waiting {
			if same++; same == maxSame {
				return "", ErrStuck
			}
		}
		if !allFailed {
			failures = 0
			key := untimed.String()
			if seen[key] && !waiting {
				before := files
				if files = s.tools.Fingerprint(ctx); files == "" {
					return "", ctx.Err()
				}
				if before != "" && files != before {
					clear(seen) // the same test run after an edit is not a repeat
				}
			}
			if !seen[key] || waiting {
				seen[key] = true
				repeats = max(repeats-1, 0)
				continue
			}
			switch repeats++; repeats {
			case repeatsToNudge:
				s.addToLastResult(keepsRepeating)
			case repeatsToStop:
				return "", ErrRepeating
			}
			continue
		}
		switch failures++; failures {
		case failuresToNudge:
			s.addToLastResult(keepsFailing)
		case failuresToStop:
			return "", ErrFailing
		}
	}
	return s.summarize(ctx, obs, startTokens)
}

// summarize gives the model one last turn to say what is done and what is left.
// Whatever comes of it, the run has failed with ErrMaxTurns, unless ctx has ended.
func (s *Session) summarize(ctx context.Context, obs Observer, startTokens int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if s.client.RunTokens > 0 && s.Tokens-startTokens >= s.client.RunTokens {
		return "", ErrMaxTurns
	}
	s.addToLastResult(outOfTurns)
	// Without "tools", some APIs reject a history that has calls.
	client := s.client
	client.Params = map[string]json.RawMessage{}
	maps.Copy(client.Params, s.client.Params)
	client.Params["tool_choice"] = json.RawMessage(`"none"`)
	out, _, err := s.ask(ctx, client, obs, startTokens)
	if err != nil || ctx.Err() != nil || out.Choices[0].FinishReason == "content_filter" {
		// The next prompt has its own turns, so the note would be wrong there.
		last := &s.messages[len(s.messages)-1]
		text := strings.TrimSuffix(*last.Content, outOfTurns)
		last.Content = &text
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", ErrMaxTurns
	}
	reply := out.Choices[0].Message
	text := show(&reply, out.Choices[0].Cut(), obs)
	reply.ToolCalls = nil // some servers ignore tool_choice, and a call without a result breaks the history
	s.addAnswer(reply, text)
	return text, ErrMaxTurns
}

// show passes a reply on to obs, and returns its text.
func show(reply *llm.Message, cut bool, obs Observer) string {
	text := ""
	if reply.Content != nil {
		text = *reply.Content
	}
	thought := ""
	for _, r := range []*string{reply.ReasoningContent, reply.Reasoning} {
		if r != nil && strings.TrimSpace(thought) == "" {
			thought = *r
		}
	}
	if len(reply.ToolCalls) == 0 && strings.TrimSpace(text) == "" {
		reply.Parts = nil // without text they are only thinking
		if !cut {
			// Some servers put the whole answer here, such as vLLM with the wrong
			// reasoning parser. In a content list the answer has a part of its own,
			// so thinking alone there (reply.Thinking) is no answer.
			text, thought = thought, ""
		}
	}
	if thought += reply.Thinking; strings.TrimSpace(thought) != "" && obs.Thought != nil {
		obs.Thought(thought)
	}
	if text != "" && obs.Text != nil {
		obs.Text(text)
	}
	return text
}

// addAnswer puts a reply without tool calls into the history.
func (s *Session) addAnswer(reply llm.Message, text string) {
	reply.Role, reply.Content = "assistant", &text
	if strings.TrimSpace(text) == "" {
		stored := emptyReply
		reply.Content, reply.Parts = &stored, nil
	}
	s.messages = append(s.messages, reply)
}

// addToLastResult tells the model something as part of a tool's result, as some
// APIs reject a user message after one.
func (s *Session) addToLastResult(note string) {
	last := &s.messages[len(s.messages)-1]
	text := *last.Content + note
	last.Content = &text
}

// ask is one turn: it asks the model, with a shorter history if that is needed.
// startTokens is what the session had used before the run.
func (s *Session) ask(ctx context.Context, client llm.Client, obs Observer, startTokens int) (out llm.Completion, shrunk bool, err error) {
	shrunk = s.shrink(client.ContextTokens * bytesPerToken)
	out, err = s.complete(ctx, client, obs, s.Tokens-startTokens)
	for errors.Is(err, llm.ErrTooLong) && s.shrink(s.size()/2) {
		shrunk = true
		out, err = s.complete(ctx, client, obs, s.Tokens-startTokens)
	}
	if err == nil {
		s.Turns++
	}
	return out, shrunk, err
}

// complete asks the model once, and counts the tokens of failed tries too.
// used is what the run has used before.
func (s *Session) complete(ctx context.Context, client llm.Client, obs Observer, used int) (llm.Completion, error) {
	if client.RunTokens > 0 {
		client.RunTokens = max(client.RunTokens-used, 1) // 0 would be no limit
	}
	client.Retry = obs.Retry
	start, in, output := time.Now(), s.InputTokens, s.OutputTokens
	out, err := client.Complete(ctx, s.messages, toolDefs(s.tools.List))
	for _, u := range []llm.Usage{out.Failed, out.Usage} {
		s.Tokens += u.TotalTokens
		s.InputTokens += u.PromptTokens
		s.OutputTokens += u.CompletionTokens
	}
	if obs.Asked != nil {
		obs.Asked(time.Since(start), s.InputTokens-in, s.OutputTokens-output)
	}
	return out, err
}

func (s *Session) call(ctx context.Context, call llm.ToolCall, cut bool, obs Observer) (result string, failed bool) {
	args := json.RawMessage(call.Function.Arguments)
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	t := tools.Tool{Name: call.Function.Name, Title: call.Function.Name, Kind: acp.ToolKindOther}
	at := slices.IndexFunc(s.tools.List, func(have tools.Tool) bool { return have.Name == t.Name })
	if at >= 0 {
		t = s.tools.List[at]
	}
	refusal := ""
	switch {
	case cut:
		refusal = cutCall
	case !json.Valid(args):
		refusal = "error: arguments are not valid JSON"
	case at < 0:
		refusal = "error: unknown tool " + t.Name
	}
	if !json.Valid(args) {
		args, _ = json.Marshal(string(args)) // to show them
	}
	if obs.ToolStart != nil {
		obs.ToolStart(call.ID, t, args)
	}
	if refusal != "" {
		result, failed = refusal, true
	} else {
		out, err := runTool(ctx, call.ID, t, args, obs)
		if t.Name == "bash" && !errors.Is(err, errNotAllowed) && !errors.Is(err, tools.ErrBadArgs) {
			s.bashFailed = err != nil
		}
		if err != nil {
			out = fmt.Sprintf("%s\nerror: %v", out, err)
		}
		result, failed = out, err != nil
	}
	if obs.ToolEnd != nil {
		obs.ToolEnd(call.ID, result, failed)
	}
	return result, failed
}

func runTool(ctx context.Context, id string, t tools.Tool, args json.RawMessage, obs Observer) (string, error) {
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
	if obs.ToolRun != nil {
		obs.ToolRun(id)
	}
	if err := ctx.Err(); err != nil { // the answer can come too late, and file tools do not look
		return "", err
	}
	return t.Run(ctx, args)
}
