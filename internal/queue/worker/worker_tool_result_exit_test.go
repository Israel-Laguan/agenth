package worker

import (
	"testing"

	agenthooks "agentd/internal/agent/hooks"
	"agentd/internal/sandbox"
)

func TestToolResultExitCode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		tr   agenthooks.ToolResult
		want int
	}{
		{"success", agenthooks.SuccessResult("c1", "ok", 0), 0},
		{
			"bash_failure", agentClassifyBuiltinToolResult("c1", agenthooks.ToolNameBash, agentSandboxFailureJSON(sandbox.Result{ExitCode: 127}), 0), 127,
		},
		{
			"bash_failure_zero_exit_code", agentClassifyBuiltinToolResult("c1", agenthooks.ToolNameBash, agentSandboxFailureJSON(sandbox.Result{}), 0), -1,
		},
		{
			"bash_failure_missing_exit_code", agentClassifyBuiltinToolResult("c1", agenthooks.ToolNameBash, agenthooks.ToolErrorPrefix+`{"error":"boom"}`, 0), -1,
		},
		{"vetoed", agenthooks.VetoedResult("c1", "blocked"), -1},
		{"error_no_code", agenthooks.NonRetryableErrorResult("c1", "fail", "", 0), -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := toolResultExitCode(tt.tr); got != tt.want {
				t.Fatalf("toolResultExitCode() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestSuccessResult_Fields(t *testing.T) {
	t.Parallel()
	tr := agenthooks.SuccessResult("call-1", "output", 42)
	if tr.CallID != "call-1" {
		t.Errorf("CallID = %q, want call-1", tr.CallID)
	}
	if tr.Status != agenthooks.ToolStatusSuccess {
		t.Errorf("Status = %s, want success", tr.Status)
	}
	if tr.Content != "output" {
		t.Errorf("Content = %q, want output", tr.Content)
	}
	if tr.Error != nil {
		t.Errorf("Error = %v, want nil", tr.Error)
	}
	if tr.Retryable {
		t.Error("Retryable = true, want false")
	}
	if tr.ElapsedMs != 42 {
		t.Errorf("ElapsedMs = %d, want 42", tr.ElapsedMs)
	}
}

func TestErrorResult_Fields(t *testing.T) {
	t.Parallel()
	tr := agenthooks.ErrorResult("call-2", "oops", "E001", 10)
	if tr.Status != agenthooks.ToolStatusError {
		t.Errorf("Status = %s, want error", tr.Status)
	}
	if !tr.Retryable {
		t.Error("Retryable = false, want true")
	}
	if tr.Error == nil {
		t.Fatal("Error is nil")
	}
	if tr.Error.Message != "oops" {
		t.Errorf("Error.Message = %q, want oops", tr.Error.Message)
	}
	if tr.Error.Code != "E001" {
		t.Errorf("Error.Code = %q, want E001", tr.Error.Code)
	}
	if !tr.Error.Retryable {
		t.Error("Error.Retryable = false, want true")
	}
}

func TestTimeoutResult_Fields(t *testing.T) {
	t.Parallel()
	tr := agenthooks.TimeoutResult("call-3", 3000)
	if tr.Status != agenthooks.ToolStatusTimeout {
		t.Errorf("Status = %s, want timeout", tr.Status)
	}
	if !tr.Retryable {
		t.Error("Retryable = false, want true")
	}
	if tr.Error == nil || tr.Error.Code != "TIMEOUT" {
		t.Error("Error.Code should be TIMEOUT")
	}
}

func TestVetoedResult_Fields(t *testing.T) {
	t.Parallel()
	tr := agenthooks.VetoedResult("call-4", "blocked")
	if tr.Status != agenthooks.ToolStatusVetoed {
		t.Errorf("Status = %s, want vetoed", tr.Status)
	}
	if tr.Retryable {
		t.Error("Retryable = true, want false")
	}
	if tr.ElapsedMs != 0 {
		t.Errorf("ElapsedMs = %d, want 0", tr.ElapsedMs)
	}
}

func TestFatalResult_Fields(t *testing.T) {
	t.Parallel()
	tr := agenthooks.FatalResult("call-5", "crash", 500)
	if tr.Status != agenthooks.ToolStatusFatal {
		t.Errorf("Status = %s, want fatal", tr.Status)
	}
	if tr.Retryable {
		t.Error("Retryable = true, want false")
	}
	if tr.Error == nil || tr.Error.Code != "FATAL" {
		t.Error("Error.Code should be FATAL")
	}
}

func TestForContext_UsesContentNotErrorMessage(t *testing.T) {
	t.Parallel()
	tr := agenthooks.NonRetryableErrorResult("c1", "original secret", "", 10)
	tr.Content = "scrubbed content"
	got := tr.ForContext()
	want := "[ERROR] scrubbed content"
	if got != want {
		t.Fatalf("ForContext() = %q, want %q (should use Content, not Error.Message)", got, want)
	}
}

func TestForContext_VetoedUsesContentNotErrorMessage(t *testing.T) {
	t.Parallel()
	tr := agenthooks.VetoedResult("c1", "original reason")
	tr.Content = "scrubbed reason"
	got := tr.ForContext()
	want := "[POLICY] Tool call blocked: scrubbed reason"
	if got != want {
		t.Fatalf("ForContext() = %q, want %q (should use Content, not Error.Message)", got, want)
	}
}

func TestForContext_FatalUsesContentNotErrorMessage(t *testing.T) {
	t.Parallel()
	tr := agenthooks.FatalResult("c1", "original crash", 10)
	tr.Content = "scrubbed crash"
	got := tr.ForContext()
	want := "[FATAL] Tool execution failed unrecoverably: scrubbed crash"
	if got != want {
		t.Fatalf("ForContext() = %q, want %q (should use Content, not Error.Message)", got, want)
	}
}
