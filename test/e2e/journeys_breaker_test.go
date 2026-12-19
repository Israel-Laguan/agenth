//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"testing"
	"time"
)

const hitlSubtaskTitleManualReview = "Manual review required:"

// TestJ09_BreakerOpens tests J09 part B: consecutive worker failures open the
// circuit breaker and produce a HUMAN handoff; then the provider returns and the
// breaker closes on its own (the recovery half, j09AwaitRecovery).
func TestJ09_BreakerOpens(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping e2e test in short mode")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	harness := NewHarness(breakerBaseURL, "breaker")
	if err := harness.WaitForHealthy(ctx, 15*time.Second); err != nil {
		t.Fatalf("J09 [boot] breaker profile not healthy on %s: %v", breakerBaseURL, err)
	}
	client := NewAPIClient(breakerBaseURL, harness.client)

	j09SetOutage(ctx, t, true)
	j09ResetBreaker(ctx, t, client)

	plan := DraftPlan{
		ProjectName:         UniqueProjectName("j09b"),
		Description:         "J09 breaker trip: every configured provider is unreachable",
		StartEmptyWorkspace: true,
		Tasks: []DraftTask{
			{Title: "J09 breaker task 1", Description: "Doomed: the gateway cascade will be exhausted."},
			{Title: "J09 breaker task 2", Description: "Doomed: the gateway cascade will be exhausted."},
			{Title: "J09 breaker task 3", Description: "Doomed: the gateway cascade will be exhausted."},
		},
	}
	materialized := materializePlan(ctx, t, client, "J09", plan)
	projectID := materialized.Project.ID

	j09AwaitBreakerOpen(ctx, t, client, projectID)
	humanTask := j09AwaitHandoff(ctx, t, client, projectID)
	if humanTask.Assignee != TaskAssigneeHuman {
		t.Fatalf("J09 [handoff] task %s assignee = %s, want HUMAN", humanTask.ID, humanTask.Assignee)
	}
	if want := hitlSubtaskTitleManualReview + " AI providers unavailable"; humanTask.Title != want {
		t.Fatalf("J09 [handoff] title = %q, want %q", humanTask.Title, want)
	}

	status := j09ReadStatus(ctx, t, client)
	t.Logf("J09-B: breaker %s after %d failure(s) (last error: %s); HUMAN task %s created in project %s",
		status.Breaker.State, status.Breaker.FailureCount, status.Breaker.LastError, humanTask.ID, projectID)

	elapsed := j09AwaitRecovery(ctx, t, client, projectID)
	t.Logf("J09-C: provider back; breaker CLOSED and work completed %s later with no reset", elapsed.Round(time.Second))
}

func j09AwaitBreakerOpen(ctx context.Context, t *testing.T, client *APIClient, projectID string) {
	t.Helper()

	deadline := time.Now().Add(60 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		if status := j09ReadStatus(ctx, t, client); status.Breaker != nil {
			last = fmt.Sprintf("%s (%d failures, err=%q)", status.Breaker.State, status.Breaker.FailureCount, status.Breaker.LastError)
			if status.Breaker.State == BreakerOpen {
				return
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("J09 [breaker] breaker never opened within 60s in project %s (last state: %s) — "+
		"tasks are not reaching the gateway, or failures are not classified as breaker failures", projectID, last)
}

func j09AwaitHandoff(ctx context.Context, t *testing.T, client *APIClient, projectID string) *Task {
	t.Helper()

	poller := NewTaskPoller(client, projectID)
	deadline := time.Now().Add(60 * time.Second)

	for time.Now().Before(deadline) {
		if task, err := poller.PollHumanHandoff(ctx); err == nil && task != nil {
			return task
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("J09 [handoff] breaker opened but no HUMAN task appeared in project %s within 60s "+
		"— is healing.enabled true on this profile?", projectID)
	return nil
}

func j09ResetBreaker(ctx context.Context, t *testing.T, client *APIClient) {
	t.Helper()

	resp, err := client.ResetBreaker(ctx)
	if err != nil {
		t.Fatalf("J09 [breaker reset] request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("J09 [breaker reset] returned %d, want 200", resp.StatusCode)
	}
}
