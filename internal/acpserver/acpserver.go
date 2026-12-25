// Package acpserver lets a parent process drive the agent over ACP.
package acpserver

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/Israel-Laguan/agenth/internal/agent"
	"github.com/Israel-Laguan/agenth/internal/llm"
	"github.com/Israel-Laguan/agenth/internal/tools"
)

// Serve takes orders from a parent process over in and out until it
// disconnects or ctx ends. servers are added to those each session asks for.
func Serve(ctx context.Context, client llm.Client, servers []acp.McpServer, version string, in io.Reader, out io.Writer) {
	ctx, end := context.WithCancel(ctx)
	defer end()
	a := &acpAgent{ctx: ctx, client: client, servers: servers, version: version, sessions: map[acp.SessionId]*acpSession{}, ready: make(chan struct{})}
	fromParent, toSDK := io.Pipe()
	defer func() { _ = fromParent.Close() }()
	go a.readInput(in, toSDK, out)
	a.conn = acp.NewAgentSideConnection(a, countAnswers{out, &a.unanswered}, fromParent)
	a.conn.SetLogger(slog.New(slog.DiscardHandler))
	close(a.ready)
	select {
	case <-a.conn.Done():
	case <-ctx.Done():
	}
	a.mu.Lock()
	end() // no new sessions from here on
	a.mu.Unlock()
	a.starting.Wait() // their MCP servers already run
	a.mu.Lock()
	for _, s := range a.sessions {
		s.close()
	}
	a.mu.Unlock() // some answers need it
	// The SDK answers in the background, and agenth exits after this.
	for end := time.Now().Add(answerTimeout); a.unanswered.Load() > 0 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
}

// answerTimeout is short, as by then every request is cancelled.
const answerTimeout = time.Second

// unverifiedKey is where a prompt that ended normally says why its work is not
// verified. agentd reads it.
const unverifiedKey = "agenth/unverified"

type acpAgent struct {
	ctx     context.Context // ends when the parent is gone
	client  llm.Client
	servers []acp.McpServer
	version string
	conn    *acp.AgentSideConnection
	ready   chan struct{} // closed once conn is set

	mu       sync.Mutex
	sessions map[acp.SessionId]*acpSession
	starting sync.WaitGroup // sessions not in the map yet

	requests   sync.Map     // request by JSON-RPC id
	unanswered atomic.Int64 // requests the SDK has
}

type acpSession struct {
	*agent.Session
	ctx     context.Context // ends when the session closes
	end     context.CancelFunc
	running sync.Mutex      // held for one prompt at a time
	allowed map[string]bool // tools the parent always allows; guarded by running

	mu      sync.Mutex
	cancels int             // how many so far
	work    context.Context // for the prompts since the last cancel
	cancel  context.CancelFunc
}

func (s *acpSession) close() {
	s.end()
	s.running.Lock() // wait for the current prompt, so its commands are dead
	defer s.running.Unlock()
	_ = s.Close()
}

func (a *acpAgent) Initialize(context.Context, acp.InitializeRequest) (acp.InitializeResponse, error) {
	return acp.InitializeResponse{
		ProtocolVersion: acp.ProtocolVersionNumber,
		AgentInfo:       &acp.Implementation{Name: "agenth", Version: a.version},
		AuthMethods:     []acp.AuthMethod{},
		AgentCapabilities: acp.AgentCapabilities{
			McpCapabilities:     acp.McpCapabilities{Http: true},
			SessionCapabilities: acp.SessionCapabilities{Close: &acp.SessionCloseCapabilities{}},
		},
	}, nil
}

func (a *acpAgent) NewSession(ctx context.Context, p acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	a.mu.Lock()
	if err := a.ctx.Err(); err != nil {
		a.mu.Unlock()
		return acp.NewSessionResponse{}, err
	}
	a.starting.Add(1)
	a.mu.Unlock()
	defer a.starting.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(a.ctx, cancel)()
	servers := append(append([]acp.McpServer{}, a.servers...), p.McpServers...)
	inner, err := agent.NewSession(ctx, a.client, agent.Options{Dir: p.Cwd, Servers: servers, Version: a.version, Attended: true})
	if err != nil {
		return acp.NewSessionResponse{}, acp.NewInvalidParams(map[string]any{"error": err.Error()})
	}
	s := &acpSession{Session: inner, allowed: map[string]bool{}}
	s.ctx, s.end = context.WithCancel(context.Background())
	s.work, s.cancel = context.WithCancel(s.ctx)
	id := acp.SessionId(rand.Text())
	a.mu.Lock()
	a.sessions[id] = s
	a.mu.Unlock()
	return acp.NewSessionResponse{SessionId: id}, nil
}

func (a *acpAgent) session(id acp.SessionId) (*acpSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if s := a.sessions[id]; s != nil {
		return s, nil
	}
	return nil, acp.NewInvalidParams(map[string]any{"error": "unknown session"})
}

// Prompt ignores the request's own context: the SDK ends it when the session
// gets another prompt, which should wait instead.
func (a *acpAgent) Prompt(_ context.Context, p acp.PromptRequest) (acp.PromptResponse, error) {
	<-a.ready
	s, err := a.session(p.SessionId)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	var id string
	_ = p.Meta.Get(requestKey, &id)
	req := request{s.ctx, func() {}}
	if r, ok := a.requests.Load(id); ok {
		req = r.(request)
		defer a.requests.Delete(id)
	}
	defer req.cancel()
	prompt, err := promptText(p.Prompt)
	if err != nil {
		return acp.PromptResponse{}, acp.NewInvalidParams(map[string]any{"error": err.Error()})
	}
	s.mu.Lock()
	if s.work.Err() != nil && s.ctx.Err() == nil {
		s.work, s.cancel = context.WithCancel(s.ctx)
	}
	ctx := s.work
	var before int
	if p.Meta.Get(cancelsKey, &before) == nil && before < s.cancels { // cancelled before it got here
		s.mu.Unlock()
		return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
	}
	s.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(req.ctx, cancel)()
	s.running.Lock()
	defer s.running.Unlock()
	if ctx.Err() != nil { // cancelled while it waited
		return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
	}

	between := "" // parents join the messages of a prompt
	say := func(text string) {
		// A failed update means the parent is gone, which also ends ctx.
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: acp.UpdateAgentMessageText(between + text)})
		between = "\n\n"
	}
	in, out, total := s.InputTokens, s.OutputTokens, s.Tokens
	_, err = s.Run(ctx, prompt, a.observer(ctx, p.SessionId, s, say))
	var usage *acp.Usage // none when the model API reports none, as 0 would read as free
	if s.Tokens > total {
		usage = &acp.Usage{InputTokens: int64(s.InputTokens - in), OutputTokens: int64(s.OutputTokens - out), TotalTokens: int64(s.Tokens - total)}
	}
	// ACP has no stop reason for most of these, so the text says why.
	explain := func() { say(err.Error()) }
	switch {
	case ctx.Err() != nil: // also when the last reply was already there
		return acp.PromptResponse{StopReason: acp.StopReasonCancelled, Usage: usage}, nil
	case err == nil:
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn, Usage: usage}, nil
	case errors.Is(err, agent.ErrCommandFailed):
		explain()
		// The parent may count a report the model made before, so tell it too.
		meta, _ := acp.NewMeta(map[string]any{unverifiedKey: err.Error()}) // a string always encodes
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn, Usage: usage, Meta: meta}, nil
	case errors.Is(err, agent.ErrStuck), errors.Is(err, agent.ErrRepeating), errors.Is(err, agent.ErrFailing), errors.Is(err, agent.ErrMaxTurns), errors.Is(err, llm.ErrRunTokens), errors.Is(err, llm.ErrRunTime):
		explain()
		return acp.PromptResponse{StopReason: acp.StopReasonMaxTurnRequests, Usage: usage}, nil
	case errors.Is(err, agent.ErrMaxTokens):
		return acp.PromptResponse{StopReason: acp.StopReasonMaxTokens, Usage: usage}, nil
	case errors.Is(err, agent.ErrRefused):
		if s.Forgot() {
			err = fmt.Errorf("%w; what the tools did before that is not undone", err)
		}
		explain()
		return acp.PromptResponse{StopReason: acp.StopReasonRefusal, Usage: usage}, nil
	}
	data := map[string]any{"error": err.Error()}
	if usage != nil { // an error answer has no field for it
		data["usage"] = usage
	}
	return acp.PromptResponse{}, acp.NewInternalError(data)
}

func promptText(blocks []acp.ContentBlock) (string, error) {
	var parts []string
	for _, b := range blocks {
		switch {
		case b.Text != nil:
			parts = append(parts, b.Text.Text)
		case b.ResourceLink != nil:
			parts = append(parts, fmt.Sprintf("[%s](%s)", b.ResourceLink.Name, b.ResourceLink.Uri))
		default:
			return "", errors.New("only text and resource links are supported in a prompt")
		}
	}
	text := strings.Join(parts, "\n")
	if strings.TrimSpace(text) == "" {
		return "", errors.New("the prompt is empty")
	}
	return text, nil
}

// observer streams a run to the parent, and asks it before any tool that can
// change something.
func (a *acpAgent) observer(ctx context.Context, id acp.SessionId, s *acpSession, say func(string)) agent.Observer {
	// A failed update means the parent is gone, which also ends ctx.
	send := func(u acp.SessionUpdate) {
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: id, Update: u})
	}
	return agent.Observer{
		Text: say,
		ToolStart: func(callID string, t tools.Tool, args json.RawMessage) {
			send(acp.StartToolCall(acp.ToolCallId(callID), t.Title,
				acp.WithStartKind(t.Kind), acp.WithStartStatus(acp.ToolCallStatusPending), acp.WithStartRawInput(args)))
		},
		Thought: func(text string) { send(acp.UpdateAgentThoughtText(text)) },
		Retry:   func(text string) { send(acp.UpdateAgentThoughtText("[" + text + "]\n")) },
		ToolRun: func(callID string) {
			send(acp.UpdateToolCall(acp.ToolCallId(callID), acp.WithUpdateStatus(acp.ToolCallStatusInProgress)))
		},
		ToolEnd: func(callID, output string, failed bool) {
			status := acp.ToolCallStatusCompleted
			if failed {
				status = acp.ToolCallStatusFailed
			}
			send(acp.UpdateToolCall(acp.ToolCallId(callID), acp.WithUpdateStatus(status),
				acp.WithUpdateContent([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(output))})))
		},
		Allow: func(ctx context.Context, callID string, t tools.Tool, args json.RawMessage) (bool, error) {
			if t.Kind == acp.ToolKindRead || s.allowed[t.Name] {
				return true, nil
			}
			resp, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{
				SessionId: id,
				ToolCall:  acp.ToolCallUpdate{ToolCallId: acp.ToolCallId(callID), Title: acp.PatchSet(t.Title), Kind: acp.PatchSet(t.Kind), RawInput: acp.PatchSet(args)},
				Options: []acp.PermissionOption{
					{OptionId: "once", Name: "Allow", Kind: acp.PermissionOptionKindAllowOnce},
					{OptionId: "always", Name: "Always allow " + t.Title, Kind: acp.PermissionOptionKindAllowAlways},
					{OptionId: "reject", Name: "Reject", Kind: acp.PermissionOptionKindRejectOnce},
				},
			})
			if err != nil || resp.Outcome.Selected == nil {
				return false, err
			}
			choice := resp.Outcome.Selected.OptionId
			if choice == "always" {
				s.allowed[t.Name] = true
			}
			return choice == "once" || choice == "always", nil
		},
	}
}

// Cancel only gets here for an unknown session: readInput handles the others.
func (a *acpAgent) Cancel(context.Context, acp.CancelNotification) error { return nil }

func (a *acpAgent) CloseSession(_ context.Context, p acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	s, err := a.session(p.SessionId)
	if err != nil {
		return acp.CloseSessionResponse{}, err
	}
	a.mu.Lock()
	delete(a.sessions, p.SessionId)
	a.mu.Unlock()
	s.close()
	return acp.CloseSessionResponse{}, nil
}

// The rest of the protocol is optional and not advertised.

func (a *acpAgent) Authenticate(context.Context, acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	return acp.AuthenticateResponse{}, acp.NewMethodNotFound(acp.AgentMethodAuthenticate)
}

func (a *acpAgent) Logout(context.Context, acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, acp.NewMethodNotFound(acp.AgentMethodLogout)
}

func (a *acpAgent) DeleteSession(context.Context, acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	return acp.DeleteSessionResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionDelete)
}

func (a *acpAgent) ListSessions(context.Context, acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	return acp.ListSessionsResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionList)
}

func (a *acpAgent) ResumeSession(context.Context, acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	return acp.ResumeSessionResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionResume)
}

func (a *acpAgent) SetSessionConfigOption(context.Context, acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	return acp.SetSessionConfigOptionResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionSetConfigOption)
}

func (a *acpAgent) SetSessionMode(context.Context, acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	return acp.SetSessionModeResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionSetMode)
}
