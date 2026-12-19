package worker

import (
	"context"
	"fmt"
	"log/slog"

	agentcontext "agentd/internal/agent/context"
	"agentd/internal/models"
	"agentd/internal/queue/worker/agentic"
)

var _ agentic.Host = (*Worker)(nil)

// HandleGoalStalled blocks a task whose goal has stalled. The goal tracker is
// harness state, so this agentic.Host method lives in the host file (T-082).
func (w *Worker) HandleGoalStalled(ctx context.Context, task models.Task, gt *agentcontext.GoalTracker) error {
	goal := gt.Goal()
	if goal == nil {
		return nil
	}
	description := fmt.Sprintf(
		"The agent's goal has stalled after %d turns with %.0f%% progress.\n\nCompleted: %d/%d criteria\nBlocked: %d criteria\n\nBlocked criteria:\n%s",
		goal.TurnsActive,
		goal.ProgressRatio()*100,
		len(goal.CompletedCriteria),
		len(goal.SuccessCriteria),
		len(goal.BlockedCriteria),
		formatCriteria(goal.BlockedCriteria),
	)
	if fresh, err := w.store.GetTask(ctx, task.ID); err != nil {
		slog.Warn("failed to refresh task version for goal stall handoff", "task_id", task.ID, "error", err)
	} else if fresh != nil {
		task = *fresh
	}
	_, _, err := w.store.BlockTaskWithSubtasks(ctx, task.ID, task.UpdatedAt, []models.DraftTask{{
		Title:       "Goal stalled: manual review required",
		Description: description,
		Assignee:    models.TaskAssigneeHuman,
	}})
	if err != nil {
		w.Emit(ctx, task, "ERROR", err.Error())
		return err
	}
	w.Emit(ctx, task, string(models.EventTypeGoalStalled), truncate(description, 1000))
	return nil
}
