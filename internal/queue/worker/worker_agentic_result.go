package worker

import (
	agenthooks "agentd/internal/agent/hooks"
	"agentd/internal/models"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

func (w *Worker) RecordLoopResult(result LoopResult) {
	if w.h().loopResultRecorder != nil {
		w.h().loopResultRecorder(result)
	}
}

// handleLoopResult maps a typed loop outcome to existing store side effects.
// Full recovery strategies (summarize-and-continue, decomposition) are Tasks 23/27/28.
func (w *Worker) handleLoopResult(ctx context.Context, task models.Task, result LoopResult) {
	// Pre-task clarification can extend the description and bump the task's
	// version before the loop runs. Re-read it so the optimistic-locked writes
	// below do not conflict and leave the task stuck in RUNNING.
	if fresh, err := w.store.GetTask(ctx, task.ID); err != nil {
		slog.Warn("failed to refresh task version for loop result", "task_id", task.ID, "error", err)
	} else if fresh != nil {
		task = *fresh
	}
	switch result.Status {
	case LoopSuccessfulCompletion:
		// applyAgenticResult already committed the text from ResultCompleted.
	case LoopBudgetExhausted:
		payload := result.Meta.LastError
		if payload == "" {
			payload = "context or token budget exhausted"
		}
		w.Emit(ctx, task, "LOOP_BUDGET_EXHAUSTED", payload)
		w.handleAgentFailure(ctx, task, payload)
	case LoopTurnLimitExceeded:
		w.handleIterationExceeded(ctx, task)
	case LoopToolFailure:
		payload := result.Meta.LastError
		if result.Meta.ToolName != "" {
			payload = fmt.Sprintf("tool %s failed: %s", result.Meta.ToolName, payload)
		}
		if payload == "" {
			payload = "required tool failed repeatedly"
		}
		w.handleAgenticToolFailure(ctx, task, result.Meta, payload)
	default:
		parts := []string{"status=" + result.Status.String()}
		if result.Meta.LastError != "" {
			parts = append(parts, "last_error="+result.Meta.LastError)
		}
		if result.Meta.ToolName != "" {
			parts = append(parts, "tool="+result.Meta.ToolName)
		}
		if len(parts) == 1 {
			parts = append(parts, "unknown loop status")
		}
		w.Emit(ctx, task, "LOOP_UNKNOWN_STATUS", strings.Join(parts, " "))
		w.handleAgentFailure(ctx, task, strings.Join(parts, " "))
	}
}

// handleAgenticToolFailure routes an agentic LoopToolFailure. A tool refused by
// an unavailable required jail is terminal for the same reason as an unavailable jail in
// handleFailedSandboxResult (the model cannot fix a missing jail); a
// no-progress stop or an unverified finish goes to a human; any other tool
// failure, including a finish right after a failed command, keeps the retry
// path (B-052, T-055b gap 3).
func (w *Worker) handleAgenticToolFailure(ctx context.Context, task models.Task, meta LoopMeta, payload string) {
	if meta.ErrorCode == agenthooks.ToolErrorCodeSandboxUnavailable {
		w.failTerminal(ctx, task, fmt.Errorf("%w: %s", models.ErrSandboxUnavailable, payload), models.TaskStateFailed)
		return
	}
	if meta.ErrorCode == agenthooks.ToolErrorCodeNoProgress || meta.ErrorCode == agenthooks.ToolErrorCodeUnverified {
		// A retry would run the same cycle again (B-081); a human has to fix
		// the cause, e.g. expose the toolchain with sandbox.toolchain_paths.
		w.failTerminal(ctx, task, errors.New(payload), models.TaskStateFailedRequiresHuman)
		return
	}
	w.handleAgentFailure(ctx, task, payload)
}
