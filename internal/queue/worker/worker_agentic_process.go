package worker

// processAgentic runs the builtin agentic engine for one task attempt.

import (
	"context"

	"agentd/internal/models"
	"agentd/internal/queue/worker/agentic"
)

// processAgentic runs the builtin agentic engine for one task attempt.
func (w *Worker) processAgentic(ctx context.Context, task models.Task, project models.Project, profile models.AgentProfile) (LoopResult, bool) {
	engine := agentic.NewEngine(agentic.Config{
		Store: w.store, Gateway: w.gateway, Sandbox: w.sandbox,
		SandboxEnvAllowlist: w.sandboxEnvAllowlist,
		SandboxExtraEnv:     w.sandboxExtraEnv,
		SandboxWallTimeout:  w.sandboxWallTimeout,
		FileContextCfg:      w.fileContextCfg, DocStore: w.h().docStore,
		ContextCfg: w.contextCfg, ContextTruncation: w.contextTruncation,
		MaxToolIterations:       w.maxToolIterations,
		BudgetTracker:           w.budgetTracker,
		ContextWarningThreshold: w.contextWarningThreshold,
		ToolFailureStreak:       w.toolFailureStreak, TruncatorMax: w.truncatorMax,
		CharacterBudget: w.characterBudget, PlanningCfg: w.planningCfg,
		MessageEditor: w.h().messageEditor, CheckpointStore: w.h().checkpointStore,
		Capabilities: w.h().capabilities, TopicGuard: w.h().topicGuard,
		CriteriaMet: w.UpdateCriteriaMet,
	}, w)
	w.attempts.begin(task.ID)
	audit := w.beginTaskAudit(task, project, profile.Provider)
	result, ok := w.runAgenticAttempt(ctx, engine, task, project, profile)
	succeeded := ok && result.IsTerminalSuccess()
	audit.failed = !succeeded
	audit.reviewHandoff = succeeded && profile.RequireReview
	w.finishTaskAudit(task, project, profile.Provider, audit)
	w.attempts.finish(task.ID, succeeded)
	if succeeded {
		w.clearAttemptHandoff(ctx, task)
	}
	return result, ok
}
