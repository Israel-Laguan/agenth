package worker

import (
	"context"
	"log/slog"
	"time"

	agenthooks "agentd/internal/agent/hooks"
	wsession "agentd/internal/agent/session"
	agenttools "agentd/internal/agent/tools"
	capabilities "agentd/internal/capability"
	"agentd/internal/gateway"
	"agentd/internal/models"
	"agentd/internal/sandbox"
)

func buildWorkerHooks(
	opts WorkerOptions,
	toolExecutor *agenttools.ToolExecutor,
	sink models.EventSink,
	scrubber sandbox.Scrubber,
	store models.KanbanStore,
) *agenthooks.HookChain {
	base := opts.Hooks
	if base == nil {
		base = agenthooks.NewHookChain()
	}
	hooks := base.Clone()
	hooks.RegisterPre(agenthooks.SchemaValidationHook(agenttools.SchemaRegistryFromDefinitions(toolExecutor.Definitions())))
	if !opts.DisableCredentialDetection {
		hooks.RegisterPre(agenthooks.CredentialDetectionHook())
	}
	if len(opts.ToolCredentials) > 0 {
		store := wsession.NewEnvSecretStore(opts.ToolCredentials)
		hooks.RegisterPre(agenthooks.CredentialInjectionHook(store))
		hooks.RegisterSessionStart(agenthooks.CredentialValidationSessionHook(store))
	}
	hooks.PrependPost(agenthooks.ScrubResultHook(scrubber))
	hooks.RegisterPost(agenthooks.InjectionResistanceHook(agenthooks.ExternalToolsSet(opts.ExternalTools)))
	hooks.RegisterPost(agenthooks.AuditHook(sink, scrubber))
	if rec, ok := store.(agenthooks.ToolCallRecorder); ok {
		hooks.RegisterPost(agenthooks.ToolUseHook(rec))
	}
	return hooks
}

// AgenticToolsWithExtras builds the tool definitions and adapter index,
// merging any extra capabilities from scoped plugins (from MountAgenticHooks).
func (w *Worker) AgenticToolsWithExtras(
	ctx context.Context, toolExecutor *agenttools.ToolExecutor, extra *capabilities.Registry,
) ([]gateway.ToolDefinition, map[string]string) {
	tools, adapterIndex := w.agenticTools(ctx, toolExecutor)
	if extra == nil {
		return tools, adapterIndex
	}
	extraTools, extraIndex, err := extra.GetToolsAndAdapterIndex(ctx)
	if err != nil {
		slog.Warn("failed to get scoped capability tools", "error", err)
		return tools, adapterIndex
	}
	if adapterIndex == nil {
		adapterIndex = make(map[string]string, len(extraIndex))
	}
	for k, v := range extraIndex {
		adapterIndex[k] = v
	}
	tools = append(tools, extraTools...)
	gateway.SortTools(tools)
	return tools, adapterIndex
}

// DispatchToolWithHooks wraps dispatchToolWithProject and additionally
// runs task-scoped plugin hooks (pre and post) around the call.
func (w *Worker) DispatchToolWithHooks(
	ctx context.Context,
	sessionID, projectID, turnID string,
	taskUpdatedAt time.Time,
	call gateway.ToolCall,
	toolToAdapter map[string]string,
	toolExecutor *agenttools.ToolExecutor,
	taskHooks *agenthooks.HookChain,
	scopedCapabilities *capabilities.Registry,
	providerName string,
) (agenttools.ToolResult, bool) {
	var verdicts []string
	hookCtx := agenthooks.HookContext{
		ToolName:      call.Function.Name,
		Args:          call.Function.Arguments,
		CallID:        call.ID,
		SessionID:     sessionID,
		ProjectID:     projectID,
		Provider:      providerName,
		TurnID:        turnID,
		Timestamp:     time.Now(),
		TaskUpdatedAt: taskUpdatedAt,
		ExecCtx:       ctx,
		Verdicts:      &verdicts,
	}
	if w.budgetTracker != nil && sessionID != "" {
		hookCtx.TokenCountBefore = w.budgetTracker.Usage(sessionID)
	}

	// The command policy runs first: no plugin or approval gate lifts its deny (T-062).
	policy, reason := agenthooks.EvaluateToolCall(call.Function.Name, call.Function.Arguments)
	hookCtx.CommandPolicy = policy
	if policy == agenthooks.CommandDeny {
		tr := agenttools.VetoedResult(call.ID, reason)
		tr.Content = w.runDispatchPostHooks(hookCtx, tr, taskHooks)
		return tr, false
	}

	tr, suspended, callEnv, handled := w.applyTaskPreHooks(hookCtx, call, taskHooks)
	if handled {
		return tr, suspended
	}

	retry := w.h().toolRetrier != nil && w.toolRetries.Allows(call.Function.Name)
	tr = w.dispatchToolWithProject(ctx, sessionID, projectID, call, toolToAdapter, toolExecutor, scopedCapabilities, retry, callEnv, &hookCtx)

	if taskHooks != nil {
		hookCtx.ResultStatus = tr.Status
		hookCtx.ResultStatusSet = true
		hookCtx.ResultExitCode = tr.ExitCode
		hookCtx.ResultExitCodeSet = tr.ExitCodeSet
		tr.Content = taskHooks.RunPost(hookCtx, tr.Content)
	}
	w.finalizeDispatchAudit(hookCtx, tr)
	return tr, false
}

// applyTaskPreHooks runs task-scoped pre-hooks. When handled is true, tr and suspended are final.
func (w *Worker) applyTaskPreHooks(
	hookCtx agenthooks.HookContext,
	call gateway.ToolCall,
	taskHooks *agenthooks.HookChain,
) (tr agenttools.ToolResult, suspended bool, callEnv []string, handled bool) {
	if taskHooks == nil {
		return agenttools.ToolResult{}, false, nil, false
	}
	verdict := taskHooks.RunPre(hookCtx)
	if verdict.ShortCircuit {
		tr = agenttools.ClassifyPrecomputedToolResult(call.ID, call.Function.Name, verdict.Result, 0)
		tr.Content = w.runDispatchPostHooks(hookCtx, tr, taskHooks)
		return tr, verdict.Suspend, nil, true
	}
	if verdict.Veto && verdict.Result != "" {
		// Suspend controls agentic loop pause and status: substitute answers
		// continue as Success; human-review gates surface as Vetoed.
		if verdict.Suspend {
			tr = agenttools.VetoedResult(call.ID, verdict.Result)
			tr.Content = w.runDispatchPostHooks(hookCtx, tr, taskHooks)
			return tr, true, nil, true
		}
		tr = agenttools.SuccessResult(call.ID, verdict.Result, 0)
		tr.Content = w.runDispatchPostHooks(hookCtx, tr, taskHooks)
		return tr, false, nil, true
	}
	if verdict.Veto {
		tr = agenttools.VetoedResult(call.ID, verdict.Reason)
		tr.Content = w.runDispatchPostHooks(hookCtx, tr, taskHooks)
		return tr, verdict.Suspend, nil, true
	}
	if len(verdict.Env) > 0 {
		callEnv = append(callEnv, verdict.Env...)
	}
	return agenttools.ToolResult{}, false, callEnv, false
}

// runDispatchPostHooks runs worker-level then task-scoped post-hooks.
// Used when task pre-hooks veto before executeToolCore (which would normally
// run worker post-hooks including audit).
func (w *Worker) runDispatchPostHooks(hookCtx agenthooks.HookContext, tr agenttools.ToolResult, taskHooks *agenthooks.HookChain) string {
	hookCtx.ResultStatus = tr.Status
	hookCtx.ResultStatusSet = true
	hookCtx.ResultExitCode = tr.ExitCode
	hookCtx.ResultExitCodeSet = tr.ExitCodeSet
	content := tr.Content
	if w.hooks != nil {
		content = w.hooks.RunPost(hookCtx, content)
	}
	if taskHooks != nil {
		content = taskHooks.RunPost(hookCtx, content)
	}
	w.finalizeDispatchAudit(hookCtx, tr)
	return content
}
