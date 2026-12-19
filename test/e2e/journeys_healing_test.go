//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// TestJ07_HealingHandoff tests J07: Connector failure → HUMAN task → human
// resolution.
func TestJ07_HealingHandoff(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping e2e test in short mode")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	harness := NewHarness(healingBaseURL, "healing")
	if err := harness.WaitForHealthy(ctx, 10*time.Second); err != nil {
		t.Fatalf("J07 [boot] harness failed to become healthy: %v", err)
	}
	client := NewAPIClient(healingBaseURL, harness.client)

	j07ResetBreaker(ctx, t, client)

	plan := DraftPlan{
		ProjectName:         UniqueProjectName("j07"),
		Description:         "J07 self-healing handoff smoke task",
		StartEmptyWorkspace: true,
		Tasks: []DraftTask{
			{Title: "J07 task doomed to hit the dead connector", Description: "Any LLM call this task makes will fail."},
		},
	}
	materialized := materializePlan(ctx, t, client, "J07", plan)
	projectID := materialized.Project.ID
	parentTaskID := materialized.Tasks[0].ID

	poller := NewTaskPoller(client, projectID)
	humanTask, err := poller.WaitForHumanHandoff(ctx, 30*time.Second)
	if err != nil {
		t.Fatalf("J07 [handoff] no HUMAN task appeared (breaker never opened?): %v", err)
	}
	if humanTask.State != TaskStateReady {
		t.Fatalf("J07 [handoff] HUMAN task %s state = %s, want READY (see internal/kanban/task_breakdown.go's insertReadySubtasks)", humanTask.ID, humanTask.State)
	}

	retried := j07RetryParent(ctx, t, client, parentTaskID)

	t.Logf("J07: HUMAN task %s appeared, parent %s retried back to READY", humanTask.ID, retried.ID)
}

func j07ResetBreaker(ctx context.Context, t *testing.T, client *APIClient) {
	t.Helper()

	resp, err := client.ResetBreaker(ctx)
	if err != nil {
		t.Fatalf("J07 [breaker reset] request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("J07 [breaker reset] returned %d, want 200", resp.StatusCode)
	}
}

func j07RetryParent(ctx context.Context, t *testing.T, client *APIClient, parentTaskID string) *Task {
	t.Helper()

	resp, err := client.RetryTask(ctx, parentTaskID)
	if err != nil {
		t.Fatalf("J07 [retry] request failed: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		t.Fatalf("J07 [retry] returned %d, want 200", resp.StatusCode)
	}
	retried, err := DecodeTaskResponse(resp)
	if err != nil {
		t.Fatalf("J07 [retry] decode failed: %v", err)
	}
	if retried.State != TaskStateReady {
		t.Fatalf("J07 [retry] parent task %s state = %s, want READY (blocked parent did not resume)", retried.ID, retried.State)
	}
	return retried
}
