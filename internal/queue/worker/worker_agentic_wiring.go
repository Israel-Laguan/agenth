package worker

// Harness wiring (T-082). The pieces below are harness-only: the builtin
// agentic engine's state, its construction, and the loop-result types. They
// live in this host file, which T-071 moves out of agentd; core worker files
// neither import harness packages nor hold these types on Worker.

import (
	"log/slog"
	"runtime"
	"sync"
	"weak"

	capabilities "agentd/internal/capability"
	"agentd/internal/gateway"
	"agentd/internal/models"
	"agentd/internal/queue/safety"
	"agentd/internal/sandbox"

	agentcontext "agentd/internal/agent/context"
	wfilecontext "agentd/internal/agent/filecontext"
	agentruntime "agentd/internal/agent/runtime"
	wsession "agentd/internal/agent/session"
	agenttools "agentd/internal/agent/tools"
)

// harnessState is the harness state the builtin agentic engine needs. It lives
// off the core Worker struct; only host files read it.
type harnessState struct {
	loopResultRecorder func(LoopResult)
	toolExecutor       *agenttools.ToolExecutor
	toolRetrier        *agenttools.RetryingExecutor
	capabilities       *capabilities.Registry
	docStore           *wfilecontext.DocStore
	messageEditor      *agentcontext.MessageEditor
	checkpointStore    wsession.CheckpointStore
	topicGuard         *agentruntime.TopicGuard
	toolManifest       *agenttools.ToolManifest
}

// Loop types are harness; the core keeps only the callback shape. These aliases
// keep package callers compiling until T-071 moves the harness out.
type (
	LoopStatus = agentruntime.LoopStatus
	LoopMeta   = agentruntime.LoopMeta
	LoopResult = agentruntime.LoopResult
)

const (
	LoopSuccessfulCompletion = agentruntime.LoopSuccessfulCompletion
	LoopBudgetExhausted      = agentruntime.LoopBudgetExhausted
	LoopTurnLimitExceeded    = agentruntime.LoopTurnLimitExceeded
	LoopToolFailure          = agentruntime.LoopToolFailure
)

// NewHostWorker constructs a Worker with full harness wiring. It calls the
// core constructor, then wires harness state, sets up file context, and installs
// the tiered needs-context interceptor.
func NewHostWorker(
	store models.KanbanStore,
	gw gateway.AIGateway,
	sb sandbox.Executor,
	breaker *safety.CircuitBreaker,
	sink models.EventSink,
	opts WorkerOptions,
) *Worker {
	opts = normalizeOpts(opts)
	w := NewWorker(store, gw, sb, breaker, sink, opts)
	w.wireHarness(gw, sb, sink, w.sandboxScrubber, store, opts)
	w.setupFileContext(opts)
	w.needsContextInterceptor = w.interceptTieredNeedsContext
	return w
}

func (w *Worker) setupFileContext(opts WorkerOptions) {
	if !opts.FileContext.Enabled || opts.FileContextCachePath == "" {
		return
	}
	if docStore, err := wfilecontext.NewDocStore(opts.FileContextCachePath); err == nil {
		w.h().docStore = docStore
	} else {
		slog.Warn("file context cache disabled", "error", err)
	}
}

// wireHarness constructs the harness state read only by host files (T-082).
func (w *Worker) wireHarness(
	gw gateway.AIGateway, sb sandbox.Executor, sink models.EventSink, scrubber sandbox.Scrubber, store models.KanbanStore, opts WorkerOptions,
) {
	envVars := sandbox.BuildSandboxEnv(opts.SandboxEnvAllowlist, opts.SandboxExtraEnv)
	w.h().toolExecutor = agenttools.NewToolExecutor(sb, "", envVars, opts.SandboxWallTimeout)
	w.hooks = buildWorkerHooks(opts, w.h().toolExecutor, sink, scrubber, store)
	w.h().toolRetrier = agenttools.NewRetryingExecutor(agenttools.RetryConfig{
		MaxAttempts: opts.ToolRetries.MaxAttempts,
		BaseDelay:   opts.ToolRetries.BaseDelay,
		MaxDelay:    opts.ToolRetries.MaxDelay,
	})
	w.h().capabilities = opts.Capabilities
	w.h().checkpointStore = wsession.NewMemoryCheckpointStore()
	w.h().messageEditor = agentcontext.NewMessageEditor(w.h().checkpointStore, w.auditLogger, nil)
	w.h().topicGuard = agentruntime.NewTopicGuard(gw, opts.TopicGuard)
	w.h().toolManifest = agenttools.NewToolManifest(opts.ToolManifest)
}

// harnessStates holds each Worker's harness state, so the core Worker struct
// holds none of the fields in harnessState (T-082). The hook chain and the
// needs-context interceptor stay on Worker itself. Keys are weak and a cleanup drops the entry once the
// Worker is collected.
var harnessStates sync.Map // weak.Pointer[Worker] -> *harnessState

// h returns w's harness state, creating it on first use.
func (w *Worker) h() *harnessState {
	key := weak.Make(w)
	if s, ok := harnessStates.Load(key); ok {
		return s.(*harnessState)
	}
	s, loaded := harnessStates.LoadOrStore(key, &harnessState{})
	if !loaded {
		runtime.AddCleanup(w, func(k weak.Pointer[Worker]) { harnessStates.Delete(k) }, key)
	}
	return s.(*harnessState)
}
