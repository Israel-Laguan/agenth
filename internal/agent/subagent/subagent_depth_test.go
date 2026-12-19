package subagent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agenttools "agentd/internal/agent/tools"
	"agentd/internal/gateway"
)

func TestSubagentDelegate_NestedDelegation(t *testing.T) {
	workspace := t.TempDir()
	subagentDir := filepath.Join(workspace, ".agentd", "subagents")
	if err := os.MkdirAll(subagentDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	// Nested definition
	nestedContent := `# Subagent: nested

## Purpose

do the actual work
`
	if err := os.WriteFile(filepath.Join(subagentDir, "nested.md"), []byte(nestedContent), 0644); err != nil {
		t.Fatalf("write nested def: %v", err)
	}

	gw := &subagentMockGateway{
		responses: []gateway.AIResponse{
			{
				ToolCalls: []gateway.ToolCall{
					{ID: "1", Type: "function", Function: gateway.ToolCallFunction{
						Name:      "delegate",
						Arguments: `{"subagent":"nested","task":"do nested work"}`,
					}},
				},
			},
			{Content: "nested done"},
			{Content: "parent complete"},
		},
	}

	parentDef := SubagentDefinition{
		Name:         "parent",
		Purpose:      "delegate to nested",
		AllowedTools: []string{"delegate"},
	}

	delegate := NewSubagentDelegate(gw, nil, workspace, nil, 0, 0).WithMaxDelegationDepth(2)
	result, err := delegate.Delegate(context.Background(), parentDef, "parent task", "", "", 0.2, 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Status != SubagentStatusSuccess {
		t.Fatalf("expected success, got %s: %s", result.Status, result.Error)
	}
	if !strings.Contains(result.Output, "parent complete") {
		t.Errorf("expected output to contain 'parent complete', got: %s", result.Output)
	}

	requests := gw.requestSnapshot()
	if len(requests) != 3 {
		t.Fatalf("expected 3 gateway calls (parent, nested, parent-final), got %d", len(requests))
	}
	assertNestedDelegationRequest(t, requests[1])
}

func assertNestedDelegationRequest(t *testing.T, request gateway.AIRequest) {
	t.Helper()
	if len(request.Messages) == 0 {
		t.Fatal("nested delegation request has no messages")
	}
	nestedMessages := request.Messages
	if !requestContainsText(nestedMessages, "do the actual work") {
		t.Errorf("nested request does not include the nested purpose: %#v", nestedMessages)
	}
	if !requestContainsText(nestedMessages, "do nested work") {
		t.Errorf("nested request does not include the delegated task: %#v", nestedMessages)
	}
}

func requestContainsText(messages []gateway.PromptMessage, text string) bool {
	for _, message := range messages {
		if strings.Contains(message.Content, text) {
			return true
		}
	}
	return false
}

func TestSubagentDelegate_ExecuteToolDepthExceeded(t *testing.T) {
	t.Parallel()

	delegate := NewSubagentDelegate(nil, nil, t.TempDir(), nil, 0, 0)
	toolExec := agenttools.NewToolExecutor(nil, t.TempDir(), nil, 0)

	def := SubagentDefinition{
		Name:         "test",
		Purpose:      "test",
		AllowedTools: []string{"delegate"},
	}

	call := gateway.ToolCall{
		ID:   "1",
		Type: "function",
		Function: gateway.ToolCallFunction{
			Name:      "delegate",
			Arguments: `{"subagent":"nested","task":"do something"}`,
		},
	}

	result := delegate.ExecuteTool(context.Background(), call, def, toolExec)
	if !strings.Contains(result, "depth exceeded") {
		t.Errorf("expected depth exceeded error, got: %s", result)
	}
}
