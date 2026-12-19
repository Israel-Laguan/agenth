package worker

import (
	"fmt"

	agenttools "agentd/internal/agent/tools"
	"agentd/internal/gateway"
	"agentd/internal/models"
)

// RecordAttemptFailure remembers the first failing shell command of the attempt
// that is running.
func (w *Worker) RecordAttemptFailure(task models.Task, call gateway.ToolCall, tr agenttools.ToolResult) {
	command := bashCommandOf(call)
	if command == "" {
		return
	}
	w.attempts.recordFirst(task.ID, attemptFailure{command: command, failure: tr.Content})
}

// RepeatedAttemptFailure returns the refusal feedback for a bash call that sends
// the command that failed first in the previous attempt. The command is not run
// again blind: the failure goes back to the model instead (B-043).
func (w *Worker) RepeatedAttemptFailure(task models.Task, call gateway.ToolCall) (string, bool) {
	if call.Function.Name != agenttools.ToolNameBash {
		return "", false
	}
	previous := w.attempts.lastFailure(task.ID)
	if previous == nil || bashCommandOf(call) != previous.command {
		return "", false
	}
	return fmt.Sprintf("This command failed in the previous attempt and was not run again. Change the command or the approach before you retry it. Previous failure: %s", truncate(previous.failure, 500)), true
}
