package worker

import (
	"agentd/internal/models"
	"context"
	"fmt"
	"log/slog"
)

func (w *Worker) tryTieredOrigin(ctx context.Context, task models.Task, steps []models.Task, stepsKnown bool, stepsErr error) bool {
	if w.isTieredStep(task) {
		return false
	}
	if stepsErr != nil {
		slog.Error("tiered: failed to list origin steps", "task_id", task.ID, "error", stepsErr)
		w.requeue(ctx, task, stepsErr.Error())
		return true
	}
	if stepsKnown {
		if w.tryResolveTieredOriginSteps(ctx, task, steps) {
			return true
		}
	} else if w.tryResolveTieredOrigin(ctx, task) {
		return true
	}
	if !w.ShouldRunTiered(task) {
		return false
	}
	w.persistTieredDAG(ctx, task)
	return true
}

func (w *Worker) dispatchTieredStep(ctx context.Context, task models.Task, project models.Project, profile models.AgentProfile) bool {
	if !w.isTieredStep(task) {
		return false
	}
	parents, err := w.store.ListParentTasksByRelation(ctx, task.ID, models.TaskRelationSpawnedBy)
	if err != nil {
		slog.Error("tiered: failed to look up SPAWNED_BY parents", "task_id", task.ID, "error", err)
		w.FailHard(ctx, task, fmt.Errorf("tiered parent lookup failed: %w", err))
		return true
	}
	if len(parents) == 0 {
		slog.Error("tiered step has no SPAWNED_BY origin parent", "task_id", task.ID, "agent_id", task.AgentID)
		w.FailHard(ctx, task, fmt.Errorf("tiered step %s has no SPAWNED_BY origin parent", task.ID))
		return true
	}
	dependencies, err := w.store.ListParentTasksByRelation(ctx, task.ID, models.TaskRelationDependsOn)
	if err != nil {
		w.FailHard(ctx, task, fmt.Errorf("tiered dependency lookup failed: %w", err))
		return true
	}
	for _, dependency := range dependencies {
		if dependency.State == models.TaskStateNeedsContext {
			if w.handleNeedsContextDep(ctx, task, dependency, parents[0]) {
				return true
			}
		}
	}
	w.processTieredStep(ctx, task, project, profile, w.tieredStepKind(task), parents[0])
	return true
}
