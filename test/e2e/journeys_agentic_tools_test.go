//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func agenticTask(ctx context.Context, t *testing.T, client *APIClient, tag string, calls ...ScriptedToolCall) *Task {
	t.Helper()

	agentID, err := client.CreateAgent(ctx, UniqueProjectName(strings.ToLower(tag)), "litellm", "agentd")
	if err != nil {
		t.Fatalf("%s [agent] %v", tag, err)
	}
	materialized := materializePlan(ctx, t, client, tag, DraftPlan{
		ProjectName:         UniqueProjectName(strings.ToLower(tag)),
		Description:         tag + " agentic tool path",
		StartEmptyWorkspace: true,
		Tasks: []DraftTask{{
			Title:       tag + " scripted tool calls",
			Description: "Run the scripted tool calls. " + ToolCallsTag(calls...),
			AgentID:     agentID,
		}},
	})
	poller := NewTaskPoller(client, materialized.Project.ID)
	task, err := poller.WaitForTaskState(ctx, materialized.Tasks[0].ID, TaskStateCompleted, 90*time.Second)
	if err != nil {
		t.Fatalf("%s [run] task did not complete: %v (last observed: %+v)", tag, err, task)
	}
	return task
}

type toolResult struct {
	ToolName      string `json:"tool_name"`
	ExitCode      int    `json:"exit_code"`
	OutputSummary string `json:"output_summary"`
}

func toolResultEvents(ctx context.Context, t *testing.T, client *APIClient, tag, taskID string) []toolResult {
	t.Helper()
	events, err := client.ListTaskEvents(ctx, taskID)
	if err != nil {
		t.Fatalf("%s [events] %v", tag, err)
	}
	var out []toolResult
	for _, e := range events {
		if e.Type != "TOOL_RESULT" {
			continue
		}
		var r toolResult
		if err := json.Unmarshal([]byte(e.Payload), &r); err != nil {
			t.Fatalf("%s [events] TOOL_RESULT payload %q: %v", tag, e.Payload, err)
		}
		out = append(out, r)
	}
	return out
}

func TestJ20_AgenticOversizedToolResultIsCut(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping e2e test in short mode")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	harness := NewHarness(baseURL, "default")
	if err := harness.WaitForHealthy(ctx, 10*time.Second); err != nil {
		t.Fatalf("J20 [boot] harness failed to become healthy: %v", err)
	}
	client := NewAPIClient(baseURL, harness.client)
	const rawSize = 56000
	task := agenticTask(ctx, t, client, "J20", ScriptedToolCall{Name: "bash", Arguments: map[string]any{
		"command": "echo HEAD-MARK; yes filler | head -n 8000; echo TAIL-MARK",
	}})

	requests, err := NewMockLLMClient(mockLLMBaseURL).Requests(ctx)
	if err != nil {
		t.Fatalf("J20 [mock capture] %v", err)
	}
	var toolMessage string
	for _, r := range requests {
		if r.taskID() != task.ID {
			continue
		}
		for _, m := range r.Messages {
			if m.Role == "tool" {
				toolMessage = m.Content
			}
		}
	}
	row := execTurnRow(ctx, t, client, task.ID, 2)
	t.Logf("J20 [composition] input chars %d, mix %v, truncated %d, cut by %v", row.InputChars, row.MixChars, row.TruncatedCalls, row.CutBy)
	if row.MixChars["tool_results"] == 0 || row.MixChars["system"] == 0 || row.TruncatedCalls == 0 {
		t.Fatalf("J20 [composition] want a tool-result and system share and a cut call, got mix %v truncated %d", row.MixChars, row.TruncatedCalls)
	}
	if toolMessage == "" {
		t.Fatalf("J20 [mock capture] no request for task %s carried a tool result", task.ID)
	}
	if len(toolMessage) >= rawSize {
		t.Fatalf("J20 [truncation] tool result was sent whole (%d bytes), want it cut below %d", len(toolMessage), rawSize)
	}
	for _, want := range []string{"HEAD-MARK", "TAIL-MARK", "【...】"} {
		if !strings.Contains(toolMessage, want) {
			t.Fatalf("J20 [truncation] cut tool result lacks %q (len %d)", want, len(toolMessage))
		}
	}
}

func TestJ21_AgenticRepeatedReadIsCounted(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping e2e test in short mode")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	harness := NewHarness(baseURL, "default")
	if err := harness.WaitForHealthy(ctx, 10*time.Second); err != nil {
		t.Fatalf("J21 [boot] harness failed to become healthy: %v", err)
	}
	client := NewAPIClient(baseURL, harness.client)
	read := ScriptedToolCall{Name: "read", Arguments: map[string]any{"path": "notes.txt"}}
	task := agenticTask(ctx, t, client, "J21",
		ScriptedToolCall{Name: "bash", Arguments: map[string]any{"command": "echo hello > notes.txt"}}, read, read)

	use := toolUse(ctx, t, client, task.ID)
	t.Logf("J21 [tool use] tools %+v, reads %d, read bytes %d, re-read bytes %d, repeated %+v",
		use.Tools, use.Reads, use.ReadBytes, use.RereadBytes, use.RepeatedReads)
	if use.Reads != 2 || len(use.RepeatedReads) != 1 || use.RepeatedReads[0].Path != "notes.txt" || use.RepeatedReads[0].Reads != 2 || use.RereadBytes == 0 {
		t.Fatalf("J21 [tool use] want notes.txt read twice with re-read bytes, got %+v", use)
	}
}
