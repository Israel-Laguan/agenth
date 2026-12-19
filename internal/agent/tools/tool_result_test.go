package tools

import (
	hooks "agentd/internal/agent/hooks"
	"testing"
)

func TestToolStatus_String(t *testing.T) {
	t.Parallel()
	tests := []struct {
		status hooks.ToolStatus
		want   string
	}{
		{hooks.ToolStatusSuccess, "success"},
		{hooks.ToolStatusError, "error"},
		{hooks.ToolStatusTimeout, "timeout"},
		{hooks.ToolStatusVetoed, "vetoed"},
		{hooks.ToolStatusFatal, "fatal"},
		{hooks.ToolStatus(99), "unknown"},
	}
	for _, tt := range tests {
		if got := tt.status.String(); got != tt.want {
			t.Errorf("ToolStatus(%d).String() = %q, want %q", tt.status, got, tt.want)
		}
	}
}

func TestForContext_Success(t *testing.T) {
	t.Parallel()
	tr := hooks.SuccessResult("c1", "file contents here", 50)
	if got := tr.ForContext(); got != "file contents here" {
		t.Fatalf("ForContext() = %q, want raw content", got)
	}
}

func TestForContext_Vetoed(t *testing.T) {
	t.Parallel()
	tr := hooks.VetoedResult("c1", "dangerous command blocked")
	got := tr.ForContext()
	want := "[POLICY] Tool call blocked: dangerous command blocked"
	if got != want {
		t.Fatalf("ForContext() = %q, want %q", got, want)
	}
}

func TestForContext_Vetoed_DescribesPolicyNotTechnicalFailure(t *testing.T) {
	t.Parallel()
	tr := hooks.VetoedResult("c1", "rm -rf / not allowed")
	got := tr.ForContext()
	if got == "" {
		t.Fatal("ForContext() should not be empty")
	}
	if tr.Status != hooks.ToolStatusVetoed {
		t.Fatalf("Status = %s, want vetoed", tr.Status)
	}
	// Must describe a policy constraint, not a technical failure.
	if got != "[POLICY] Tool call blocked: rm -rf / not allowed" {
		t.Fatalf("ForContext() = %q, want policy prefix", got)
	}
}

func TestForContext_Timeout(t *testing.T) {
	t.Parallel()
	tr := hooks.TimeoutResult("c1", 5000)
	got := tr.ForContext()
	want := "[TIMEOUT] tool did not respond within 5000ms"
	if got != want {
		t.Fatalf("ForContext() = %q, want %q", got, want)
	}
}

func TestForContext_TimeoutUsesMutatedContent(t *testing.T) {
	t.Parallel()
	tr := hooks.TimeoutResult("c1", 5000)
	tr.Content = "scrubbed timeout message"
	got := tr.ForContext()
	want := "[TIMEOUT] scrubbed timeout message"
	if got != want {
		t.Fatalf("ForContext() = %q, want %q (should use Content, not ElapsedMs fallback)", got, want)
	}
}

func TestForContext_TimeoutEmptyContentFallback(t *testing.T) {
	t.Parallel()
	tr := hooks.ToolResult{CallID: "c1", Status: hooks.ToolStatusTimeout, ElapsedMs: 3000}
	got := tr.ForContext()
	want := "[TIMEOUT] Tool did not respond within 3000ms"
	if got != want {
		t.Fatalf("ForContext() = %q, want %q", got, want)
	}
}

func TestForContext_RetryableError(t *testing.T) {
	t.Parallel()
	tr := hooks.ErrorResult("c1", "connection reset", "ECONNRESET", 100)
	got := tr.ForContext()
	want := "[RETRYABLE ERROR] connection reset"
	if got != want {
		t.Fatalf("ForContext() = %q, want %q", got, want)
	}
}

func TestForContext_NonRetryableError(t *testing.T) {
	t.Parallel()
	tr := hooks.NonRetryableErrorResult("c1", "permission denied", "EPERM", 100)
	got := tr.ForContext()
	want := "[ERROR] permission denied"
	if got != want {
		t.Fatalf("ForContext() = %q, want %q", got, want)
	}
}

func TestForContext_Fatal(t *testing.T) {
	t.Parallel()
	tr := hooks.FatalResult("c1", "sandbox crashed", 200)
	got := tr.ForContext()
	want := "[FATAL] Tool execution failed unrecoverably: sandbox crashed"
	if got != want {
		t.Fatalf("ForContext() = %q, want %q", got, want)
	}
}

func TestForContext_FatalEmptyMessage(t *testing.T) {
	t.Parallel()
	tr := hooks.ToolResult{Status: hooks.ToolStatusFatal}
	got := tr.ForContext()
	want := "[FATAL] Tool execution failed unrecoverably"
	if got != want {
		t.Fatalf("ForContext() = %q, want %q", got, want)
	}
}
