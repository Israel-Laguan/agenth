package agent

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

	acp "github.com/coder/acp-go-sdk"
)

// ServeACP takes orders from a parent process over in and out until it
// disconnects or ctx ends. servers are added to those each session asks for.
func ServeACP(ctx context.Context, llm LLM, servers []acp.McpServer, in io.Reader, out io.Writer) {
	a := &acpAgent{llm: llm, servers: servers, sessions: map[acp.SessionId]*acpSession{}, ready: make(chan struct{})}
	a.conn = acp.NewAgentSideConnection(a, out, in)
	a.conn.SetLogger(slog.New(slog.DiscardHandler))
	close(a.ready)
	select {
	case <-a.conn.Done():
	case <-ctx.Done():
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, s := range a.sessions {
		s.close()
	}
}

type acpAgent struct {
	llm     LLM
	servers []acp.McpServer
	conn    *acp.AgentSideConnection
	ready   chan struct{} // closed once conn is set

	mu       sync.Mutex
	sessions map[acp.SessionId]*acpSession
}

type acpSession struct {
	*Session
	ctx     context.Context // ends when the session closes
	end     context.CancelFunc
	running sync.Mutex      // held for one prompt at a time
	allowed map[string]bool // tools the parent always allows; guarded by running

	mu     sync.Mutex
	cancel context.CancelFunc // stops the current prompt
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
		AgentInfo:       &acp.Implementation{Name: "agenth", Version: Version},
		AuthMethods:     []acp.AuthMethod{},
		AgentCapabilities: acp.AgentCapabilities{
			McpCapabilities:     acp.McpCapabilities{Http: true},
			SessionCapabilities: acp.SessionCapabilities{Close: &acp.SessionCloseCapabilities{}},
		},
	}, nil
}

func (a *acpAgent) NewSession(ctx context.Context, p acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	servers := append(append([]acp.McpServer{}, a.servers...), p.McpServers...)
	inner, err := NewSession(ctx, a.llm, Options{Dir: p.Cwd, Servers: servers, Attended: true})
	if err != nil {
		return acp.NewSessionResponse{}, acp.NewInvalidParams(map[string]any{"error": err.Error()})
	}
	s := &acpSession{Session: inner, allowed: map[string]bool{}}
	s.ctx, s.end = context.WithCancel(context.Background())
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

func (a *acpAgent) Prompt(ctx context.Context, p acp.PromptRequest) (acp.PromptResponse, error) {
	<-a.ready
	s, err := a.session(p.SessionId)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	prompt, err := promptText(p.Prompt)
	if err != nil {
		return acp.PromptResponse{}, acp.NewInvalidParams(map[string]any{"error": err.Error()})
	}
	s.running.Lock()
	defer s.running.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()

	in, out, total := s.InputTokens, s.OutputTokens, s.Tokens
	_, err = s.Run(ctx, prompt, a.observer(ctx, p.SessionId, s))
	var usage *acp.Usage // none when the model API reports none, as 0 would read as free
	if s.Tokens > total {
		usage = &acp.Usage{InputTokens: s.InputTokens - in, OutputTokens: s.OutputTokens - out, TotalTokens: s.Tokens - total}
	}
	switch {
	case err == nil, errors.Is(err, ErrCommandFailed):
		// The parent has the reply and saw the command fail, so it can judge.
		return acp.PromptResponse{StopReason: acp.StopReasonEndTurn, Usage: usage}, nil
	case ctx.Err() != nil:
		return acp.PromptResponse{StopReason: acp.StopReasonCancelled, Usage: usage}, nil
	case errors.Is(err, ErrStuck), errors.Is(err, ErrFailing):
		// ACP has no stop reason for this, so the text says why.
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: acp.UpdateAgentMessageText(err.Error())})
		return acp.PromptResponse{StopReason: acp.StopReasonMaxTurnRequests, Usage: usage}, nil
	case errors.Is(err, ErrMaxTurns):
		return acp.PromptResponse{StopReason: acp.StopReasonMaxTurnRequests, Usage: usage}, nil
	case errors.Is(err, ErrMaxTokens):
		return acp.PromptResponse{StopReason: acp.StopReasonMaxTokens, Usage: usage}, nil
	case errors.Is(err, ErrRefused):
		return acp.PromptResponse{StopReason: acp.StopReasonRefusal, Usage: usage}, nil
	}
	return acp.PromptResponse{}, acp.NewInternalError(map[string]any{"error": err.Error()})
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
func (a *acpAgent) observer(ctx context.Context, id acp.SessionId, s *acpSession) Observer {
	// A failed update means the parent is gone, which also ends ctx.
	send := func(u acp.SessionUpdate) {
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: id, Update: u})
	}
	return Observer{
		Text: func(text string) { send(acp.UpdateAgentMessageText(text)) },
		ToolStart: func(callID string, t Tool, args json.RawMessage) {
			send(acp.StartToolCall(acp.ToolCallId(callID), t.Title,
				acp.WithStartKind(t.Kind), acp.WithStartStatus(acp.ToolCallStatusPending), acp.WithStartRawInput(args)))
		},
		ToolEnd: func(callID, output string, failed bool) {
			status := acp.ToolCallStatusCompleted
			if failed {
				status = acp.ToolCallStatusFailed
			}
			send(acp.UpdateToolCall(acp.ToolCallId(callID), acp.WithUpdateStatus(status),
				acp.WithUpdateContent([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(output))})))
		},
		Allow: func(ctx context.Context, callID string, t Tool, args json.RawMessage) (bool, error) {
			if t.Kind == acp.ToolKindRead || s.allowed[t.Name] {
				return true, nil
			}
			resp, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{
				SessionId: id,
				ToolCall:  acp.ToolCallUpdate{ToolCallId: acp.ToolCallId(callID), Title: &t.Title, Kind: &t.Kind, RawInput: args},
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

// Cancel is tracked here too, because the SDK forgets a prompt's cancel when
// an earlier prompt of the same session ends after it was queued.
func (a *acpAgent) Cancel(_ context.Context, p acp.CancelNotification) error {
	s, err := a.session(p.SessionId)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
	return nil
}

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
