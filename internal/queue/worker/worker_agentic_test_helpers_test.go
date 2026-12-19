package worker

// Harness test helpers (T-082). These live in a host test file so non-host
// tests can build harness values without importing harness packages.

import (
	"context"
	"time"

	agentcontext "agentd/internal/agent/context"
	hooks "agentd/internal/agent/hooks"
	agenttools "agentd/internal/agent/tools"
	"agentd/internal/capability"
	"agentd/internal/gateway"
	"agentd/internal/sandbox"
)

// newTestToolExecutor builds an agenttools.ToolExecutor for tests.
func newTestToolExecutor(sb sandbox.Executor, dir string, env []string, timeout time.Duration) *agenttools.ToolExecutor {
	return agenttools.NewToolExecutor(sb, dir, env, timeout)
}

// newTestCapabilityRegistry builds an empty capability.Registry for tests.
func newTestCapabilityRegistry() *capability.Registry {
	return capability.NewRegistry()
}

// newInjectionTestWorker builds a worker with a fake capability for injection tests.
func newInjectionTestWorker(t interface {
	Helper()
	TempDir() string
}) (*Worker, *agenttools.ToolExecutor, *mockEventSink, map[string]string) {
	t.Helper()
	sink := &mockEventSink{}
	mockSB := &mockExecSandbox{result: sandbox.Result{Stdout: "external api response\n", Success: true}}
	registry := capability.NewRegistry()
	registry.Register("fake", fakeCapabilityCallAdapter{
		name:  "fake",
		tools: []gateway.ToolDefinition{{Name: "capability_tool", Description: "x", Parameters: &gateway.FunctionParameters{Type: "object"}}},
	})
	w := NewHostWorker(&mockAgenticStore{}, nil, mockSB, nil, sink, WorkerOptions{Capabilities: registry, MaxToolIterations: 5})
	executor := agenttools.NewToolExecutor(mockSB, t.TempDir(), sandbox.BuildSandboxEnv(nil, nil), 0)
	return w, executor, sink, map[string]string{"capability_tool": "fake"}
}

// fakeSuccessExecutor is a sandbox that always succeeds.
type fakeSuccessExecutor struct{}

func (fakeSuccessExecutor) Execute(ctx context.Context, payload sandbox.Payload) (sandbox.Result, error) {
	return sandbox.Result{Success: true}, nil
}

// Harness result-builder helpers for non-host tests (T-082).

func agentJSONErrorf(format string, args ...any) string {
	return agenttools.JSONErrorf(format, args...)
}

func agentSandboxFailureJSON(result sandbox.Result) string {
	return agenttools.SandboxFailureJSON(result)
}

func agentClassifyBuiltinToolResult(callID, toolName, raw string, elapsedMs int64) hooks.ToolResult {
	return agenttools.ClassifyBuiltinToolResult(callID, toolName, raw, elapsedMs)
}

func agentClassifyPrecomputedToolResult(callID, toolName, raw string, elapsedMs int64) hooks.ToolResult {
	return agenttools.ClassifyPrecomputedToolResult(callID, toolName, raw, elapsedMs)
}

// ---------------------------------------------------------------------------

const agentDefaultStallThreshold = agentcontext.DefaultStallThreshold

func agentNewGoalTracker(taskID, projectID string) *agentcontext.GoalTracker {
	return agentcontext.NewGoalTracker(taskID, projectID)
}
