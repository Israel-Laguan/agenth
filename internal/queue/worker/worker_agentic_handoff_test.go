package worker

import (
	"context"
	"testing"

	"agentd/internal/models"
	"agentd/internal/queue/worker/agentic"
)

func TestStoppedAtHumanUsesStoredState(t *testing.T) {
	ctx := context.Background()
	store, task, _, _ := acpTask(t, "Fix tests", "d", false)
	w := &Worker{store: store}
	if w.stoppedAtHuman(ctx, task.ID, agentic.ResultNone) {
		t.Fatal("a RUNNING task after a loop error counted as a human stop")
	}
	if (&Worker{store: nilTaskStore{store}}).stoppedAtHuman(ctx, task.ID, agentic.ResultNone) {
		t.Fatal("a missing task counted as a human stop")
	}
	if !w.stoppedAtHuman(ctx, task.ID, agentic.ResultPromptHandoff) {
		t.Fatal("prompt handoff did not count as a human stop")
	}
	if _, err := store.UpdateTaskState(ctx, task.ID, task.UpdatedAt, models.TaskStateBlocked); err != nil {
		t.Fatal(err)
	}
	if !w.stoppedAtHuman(ctx, task.ID, agentic.ResultNone) {
		t.Fatal("a BLOCKED task did not count as a human stop")
	}
}
