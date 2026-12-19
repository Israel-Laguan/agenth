package tools

import (
	"encoding/json"
	"fmt"

	"agentd/internal/agent/hooks"
	"agentd/internal/sandbox"
)

// The shared tool error codes live in agent/hooks (T-066/T-082); these aliases
// keep the harness compiling unchanged until it leaves.
const (
	ToolErrorCodeSandboxUnavailable = hooks.ToolErrorCodeSandboxUnavailable
	ToolErrorCodeNoProgress         = hooks.ToolErrorCodeNoProgress
	ToolErrorCodeUnverified         = hooks.ToolErrorCodeUnverified
	ToolErrorCodeUnverifiedCommand  = hooks.ToolErrorCodeUnverifiedCommand
)

// SandboxUnavailableJSON reports a refusal by an unavailable required jail as a
// fatal, tagged tool result: the model cannot fix a missing jail, so the
// agentic loop must stop instead of feeding the error back for another try.
func SandboxUnavailableJSON(err error) string {
	payload, marshalErr := json.Marshal(map[string]string{
		"FatalError": err.Error(),
		"Code":       ToolErrorCodeSandboxUnavailable,
	})
	if marshalErr != nil {
		return toolErrorPrefix + `{"FatalError":"sandbox backend unavailable"}`
	}
	return toolErrorPrefix + string(payload)
}

func SandboxFailureJSON(result sandbox.Result) string {
	payload, err := json.Marshal(map[string]any{
		"Success":  false,
		"ExitCode": result.ExitCode,
		"Stdout":   result.Stdout,
		"Stderr":   result.Stderr,
	})
	if err != nil {
		return toolErrorPrefix + `{"error":"failed to encode sandbox failure payload"}`
	}
	return toolErrorPrefix + string(payload)
}

// SandboxTimeoutJSON reports a command the sandbox stopped for lack of output.
// The output it printed rides along, so a prompt the command waited on can be
// recognised (PROMPT_DETECTED).
func SandboxTimeoutJSON(result sandbox.Result, err error) string {
	payload, marshalErr := json.Marshal(map[string]any{
		"error":    err.Error(),
		"TimedOut": true,
		"ExitCode": result.ExitCode,
		"Stdout":   result.Stdout,
		"Stderr":   result.Stderr,
	})
	if marshalErr != nil {
		return toolErrorPrefix + `{"error":"sandbox timed out"}`
	}
	return toolErrorPrefix + string(payload)
}

func JSONErrorf(format string, args ...any) string {
	payload, err := json.Marshal(map[string]string{
		"error": fmt.Sprintf(format, args...),
	})
	if err != nil {
		return toolErrorPrefix + `{"error":"failed to encode error payload"}`
	}
	return toolErrorPrefix + string(payload)
}
