package worker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"agentd/internal/gateway"
)

// executeDelegate — worker integration
// ---------------------------------------------------------------------------

func TestWorker_ExecuteDelegate_MissingSubagent(t *testing.T) {
	t.Parallel()

	w := &Worker{}
	dir := t.TempDir()
	toolExec := newTestToolExecutor(nil, dir, nil, 0)

	call := gateway.ToolCall{
		ID:   "1",
		Type: "function",
		Function: gateway.ToolCallFunction{
			Name:      "delegate",
			Arguments: `{"subagent":"nonexistent","task":"do something"}`,
		},
	}

	result := w.executeDelegate(context.Background(), call, toolExec)
	if !isErrorJSON(result) {
		t.Fatalf("expected error JSON, got %q", result)
	}
}

func TestWorker_ExecuteDelegate_EmptyArgs(t *testing.T) {
	t.Parallel()

	w := &Worker{}
	toolExec := newTestToolExecutor(nil, t.TempDir(), nil, 0)

	call := gateway.ToolCall{
		ID:   "1",
		Type: "function",
		Function: gateway.ToolCallFunction{
			Name:      "delegate",
			Arguments: `{"subagent":"","task":""}`,
		},
	}

	result := w.executeDelegate(context.Background(), call, toolExec)
	if !isErrorJSON(result) {
		t.Fatalf("expected error JSON for empty args, got %q", result)
	}
}

func TestWorker_DispatchTool_DelegateSuccess(t *testing.T) {
	t.Parallel()

	dir := writeSubagentDefinition(t, "helper", `# Subagent: helper

## Purpose

Help with a bounded task.
`)
	gw := &subagentMockGateway{
		responses: []gateway.AIResponse{
			{
				Content: strings.Repeat("hidden intermediate ", 8),
				ToolCalls: []gateway.ToolCall{
					{ID: "1", Type: "function", Function: gateway.ToolCallFunction{
						Name:      "read",
						Arguments: `{"path":"missing.txt"}`,
					}},
				},
			},
			{Content: "final answer"},
		},
	}
	w := &Worker{gateway: gw}
	toolExec := newTestToolExecutor(nil, dir, nil, 0)

	tr := w.DispatchTool(context.Background(), "session", gateway.ToolCall{
		ID:   "delegate-call",
		Type: "function",
		Function: gateway.ToolCallFunction{
			Name:      "delegate",
			Arguments: `{"subagent":"helper","task":"do helper work"}`,
		},
	}, nil, toolExec)

	if strings.Contains(tr.Content, "hidden intermediate") {
		t.Fatalf("parent-visible delegate result leaked subagent transcript: %s", tr.Content)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(tr.Content), &payload); err != nil {
		t.Fatalf("invalid delegate JSON: %v out=%s", err, tr.Content)
	}
	if payload["status"] != "success" || payload["output"] != "final answer" {
		t.Fatalf("unexpected delegate result: %+v", payload)
	}
}

func TestWorker_ExecuteDelegateParallel(t *testing.T) {
	t.Parallel()

	dir := writeSubagentDefinition(t, "helper", `# Subagent: helper

## Purpose

Help with bounded tasks.
`)
	w := &Worker{gateway: subagentTaskGateway{}}
	toolExec := newTestToolExecutor(nil, dir, nil, 0)

	result := w.executeDelegateParallel(context.Background(), gateway.ToolCall{
		ID:   "parallel-call",
		Type: "function",
		Function: gateway.ToolCallFunction{
			Name: "delegate_parallel",
			Arguments: `{"tasks":[` +
				`{"subagent":"helper","task":"first task"},` +
				`{"subagent":"helper","task":"second task"}` +
				`]}`,
		},
	}, toolExec, nil, nil)

	var payload []map[string]any
	if err := json.Unmarshal([]byte(result), &payload); err != nil {
		t.Fatalf("invalid delegate_parallel JSON: %v out=%s", err, result)
	}
	if len(payload) != 2 {
		t.Fatalf("expected 2 results, got %d", len(payload))
	}
	if payload[0]["output"].(string) != "first" || payload[1]["output"].(string) != "second" {
		t.Fatalf("results not in input order: %+v", payload)
	}
}

func TestWorker_ExecuteDelegateParallel_InvalidArgs(t *testing.T) {
	t.Parallel()

	w := &Worker{}
	toolExec := newTestToolExecutor(nil, t.TempDir(), nil, 0)
	result := w.executeDelegateParallel(context.Background(), gateway.ToolCall{
		ID:   "parallel-call",
		Type: "function",
		Function: gateway.ToolCallFunction{
			Name:      "delegate_parallel",
			Arguments: `{"tasks":[]}`,
		},
	}, toolExec, nil, nil)
	if !isErrorJSON(result) {
		t.Fatalf("expected error JSON for empty task list, got %q", result)
	}
}
