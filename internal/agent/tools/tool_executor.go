package tools

import (
	"context"
	"sync"
	"time"

	"agentd/internal/agent/hooks"
	"agentd/internal/gateway"
	"agentd/internal/gateway/spec"
	agentmcp "agentd/internal/mcp"
	"agentd/internal/sandbox"

	wfilecontext "agentd/internal/agent/filecontext"
)

const (
	toolNameBash             = hooks.ToolNameBash
	toolNameRead             = hooks.ToolNameRead
	toolNameWrite            = hooks.ToolNameWrite
	toolNameDelegate         = hooks.ToolNameDelegate
	toolNameDelegateParallel = hooks.ToolNameDelegateParallel
	toolNameAskHuman         = agentmcp.ToolNameAskHuman

	defaultMaxToolReadFileBytes = 10 << 20 // 10 MiB

	// toolErrorPrefix marks strings from jsonErrorf and sandboxFailureJSON so classifiers can tell
	// tool failures apart from file contents or command stdout that happen to
	// be single-key {"error":"..."} JSON.
	toolErrorPrefix = hooks.ToolErrorPrefix
)

const (
	ToolNameBash             = toolNameBash
	ToolNameRead             = toolNameRead
	ToolNameWrite            = toolNameWrite
	ToolNameDelegate         = toolNameDelegate
	ToolNameDelegateParallel = toolNameDelegateParallel
	ToolNameAskHuman         = toolNameAskHuman
	ToolErrorPrefix          = hooks.ToolErrorPrefix
)

type ToolExecutor struct {
	sandbox       sandbox.Executor
	workspacePath string
	envVars       []string
	wallTimeout   time.Duration
	maxReadBytes  int64
	filePipeline  *wfilecontext.FilePipeline
	// allowedTools carries the profile allowlist through to subagents so a
	// delegate cannot outgrow the delegating profile. Empty means unrestricted.
	allowedTools []string
	// readOnlyWorkspace makes every shell command run with the workspace mounted
	// read-only (see sandbox.Payload.ReadOnlyWorkspace), and it carries through
	// to subagents like allowedTools.
	readOnlyWorkspace bool
	// intent is the task's title and description. The sandbox's host-fact
	// evidence guard reads it (see sandbox.Payload.Intent), and it carries
	// through to subagents like readOnlyWorkspace.
	intent string
	// attrs are the task's routing attributes, which the subagents it
	// delegates to carry on their turns.
	attrs spec.TaskAttrs
	// taskID and projectID tag shell commands, so the sandbox's LOG_CHUNK
	// events are stored under the task they ran for (set by ForTask).
	taskID, projectID string

	workspaceRoot     string
	workspaceRootErr  error
	workspaceRootOnce sync.Once
}

func NewToolExecutor(sb sandbox.Executor, workspacePath string, envVars []string, wallTimeout time.Duration) *ToolExecutor {
	return &ToolExecutor{
		sandbox:       sb,
		workspacePath: workspacePath,
		envVars:       envVars,
		wallTimeout:   wallTimeout,
		maxReadBytes:  defaultMaxToolReadFileBytes,
	}
}

// ForTask tags the executor's shell commands with the task and project they
// run for. Without it, LOG_CHUNK events carried task "tool" and no project,
// and the store rejected them, so no live output reached the board.
func (t *ToolExecutor) ForTask(taskID, projectID string) *ToolExecutor {
	t.taskID = taskID
	t.projectID = projectID
	return t
}

// WithAllowedTools records the profile allowlist so delegated subagents inherit
// it. An empty list means unrestricted.
func (t *ToolExecutor) WithAllowedTools(tools []string) *ToolExecutor {
	if t == nil {
		return t
	}
	if len(tools) == 0 {
		t.allowedTools = nil
		return t
	}
	t.allowedTools = append([]string(nil), tools...)
	return t
}

// WithReadOnlyWorkspace makes the executor's shell commands run with the
// workspace mounted read-only. Only a jail can enforce that, so the sandbox
// refuses them without one.
func (t *ToolExecutor) WithReadOnlyWorkspace(readOnly bool) *ToolExecutor {
	if t == nil {
		return t
	}
	t.readOnlyWorkspace = readOnly
	return t
}

// WithIntent sets the task text the sandbox's host-fact evidence guard checks
// each shell command against (B-046).
func (t *ToolExecutor) WithIntent(intent string) *ToolExecutor {
	if t == nil {
		return t
	}
	t.intent = intent
	return t
}

// WithAttrs sets the task's routing attributes.
func (t *ToolExecutor) WithAttrs(attrs spec.TaskAttrs) *ToolExecutor {
	if t == nil {
		return t
	}
	t.attrs = attrs
	return t
}

// Attrs returns the attributes set by WithAttrs.
func (t *ToolExecutor) Attrs() spec.TaskAttrs {
	if t == nil {
		return spec.TaskAttrs{}
	}
	return t.attrs
}

// Intent returns the task text set by WithIntent.
func (t *ToolExecutor) Intent() string {
	if t == nil {
		return ""
	}
	return t.intent
}

// ReadOnlyWorkspace reports whether the executor's shell commands run with the
// workspace mounted read-only.
func (t *ToolExecutor) ReadOnlyWorkspace() bool {
	return t != nil && t.readOnlyWorkspace
}

// AllowedTools returns the profile allowlist carried by the executor.
func (t *ToolExecutor) AllowedTools() []string {
	if t == nil {
		return nil
	}
	return append([]string(nil), t.allowedTools...)
}

func (t *ToolExecutor) Execute(ctx context.Context, call gateway.ToolCall, extraEnv ...string) string {
	switch call.Function.Name {
	case toolNameBash:
		return t.executeBash(ctx, call.Function.Arguments, extraEnv...)
	case toolNameRead:
		return t.executeRead(ctx, call.Function.Arguments)
	case toolNameWrite:
		return t.executeWrite(ctx, call.Function.Arguments)
	default:
		return JSONErrorf("unknown tool: %s", call.Function.Name)
	}
}

func (t *ToolExecutor) Definitions() []gateway.ToolDefinition {
	return []gateway.ToolDefinition{
		{
			Name:        toolNameBash,
			Description: "Execute a shell command in the sandbox. Returns stdout/stderr output.",
			Parameters: &gateway.FunctionParameters{
				Type: "object",
				Properties: map[string]any{
					"command": map[string]any{"type": "string", "description": "The shell command to execute"},
				},
				Required: []string{"command"},
			},
		},
		{
			Name:        toolNameRead,
			Description: "Read a file from the workspace. Returns file contents or error.",
			Cacheable:   true,
			Parameters: &gateway.FunctionParameters{
				Type: "object",
				Properties: map[string]any{
					"path": map[string]any{"type": "string", "description": "Relative path to the file from workspace root"},
				},
				Required: []string{"path"},
			},
		},
		{
			Name:        toolNameWrite,
			Description: "Write content to a file in the workspace. Creates or overwrites.",
			Parameters: &gateway.FunctionParameters{
				Type: "object",
				Properties: map[string]any{
					"path":    map[string]any{"type": "string", "description": "Relative path to the file from workspace root"},
					"content": map[string]any{"type": "string", "description": "Content to write to the file"},
				},
				Required: []string{"path", "content"},
			},
		},
	}
}

// BuildEnv returns a copy of the executor base environment merged with extra
// KEY=VALUE pairs for a single tool call without mutating executor state.
func (t *ToolExecutor) BuildEnv(extra ...string) []string {
	out := make([]string, 0, len(t.envVars)+len(extra))
	out = append(out, t.envVars...)
	out = append(out, extra...)
	return out
}

func (t *ToolExecutor) EnvVars() []string {
	if t == nil {
		return nil
	}
	return append([]string(nil), t.envVars...)
}

func (t *ToolExecutor) WorkspacePath() string {
	if t == nil {
		return ""
	}
	return t.workspacePath
}

func (t *ToolExecutor) WallTimeout() time.Duration {
	if t == nil {
		return 0
	}
	return t.wallTimeout
}

// TaskID returns the task the executor was scoped to by ForTask, or "" for an
// executor that runs for no task.
func (t *ToolExecutor) TaskID() string {
	if t == nil {
		return ""
	}
	return t.taskID
}

func (t *ToolExecutor) SetFilePipeline(filePipeline *wfilecontext.FilePipeline) {
	if t == nil {
		return
	}
	t.filePipeline = filePipeline
}

func (t *ToolExecutor) SetMaxReadBytes(maxReadBytes int64) {
	if t == nil {
		return
	}
	t.maxReadBytes = maxReadBytes
}
