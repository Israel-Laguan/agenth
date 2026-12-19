package tools

import (
	hooks "agentd/internal/agent/hooks"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"agentd/internal/gateway"
	"agentd/internal/sandbox"
)

func TestToolExecutor_UnknownTool_ReturnsValidJSON(t *testing.T) {
	t.Parallel()
	ex := NewToolExecutor(nil, t.TempDir(), nil, 0)
	out := ex.Execute(context.Background(), gateway.ToolCall{
		Function: gateway.ToolCallFunction{Name: `weird"name`, Arguments: `{}`},
	})
	var payload map[string]string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(out, hooks.ToolErrorPrefix)), &payload); err != nil {
		t.Fatalf("invalid JSON: %v\nout=%s", err, out)
	}
	if payload["error"] == "" {
		t.Fatal("expected error field")
	}
}

func TestToolExecutor_Read_RejectsOversizedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "big.txt")
	if err := os.WriteFile(path, []byte("123456789"), 0644); err != nil {
		t.Fatal(err)
	}

	ex := NewToolExecutor(nil, dir, nil, 0)
	ex.SetMaxReadBytes(8)
	out := ex.Execute(context.Background(), gateway.ToolCall{
		Function: gateway.ToolCallFunction{
			Name:      hooks.ToolNameRead,
			Arguments: `{"path": "big.txt"}`,
		},
	})
	var payload map[string]string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(out, hooks.ToolErrorPrefix)), &payload); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if payload["error"] == "" {
		t.Fatalf("expected error, got %q", out)
	}
}

type fakeSuccessExecutor struct{}

func (fakeSuccessExecutor) Execute(ctx context.Context, payload sandbox.Payload) (sandbox.Result, error) {
	return sandbox.Result{
		Success:  true,
		Stdout:   "hello world",
		ExitCode: 0,
	}, nil
}

func TestToolExecutor_Bash_Success(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ex := NewToolExecutor(fakeSuccessExecutor{}, dir, nil, 0)
	out := ex.Execute(context.Background(), gateway.ToolCall{
		Function: gateway.ToolCallFunction{
			Name:      hooks.ToolNameBash,
			Arguments: `{"command": "cat test.txt"}`,
		},
	})
	if out != "hello world" {
		t.Fatalf("expected %q, got %q", "hello world", out)
	}
}

func TestToolExecutor_Bash_ValidationFailure(t *testing.T) {
	t.Parallel()
	ex := NewToolExecutor(nil, t.TempDir(), nil, 0)
	out := ex.Execute(context.Background(), gateway.ToolCall{
		Function: gateway.ToolCallFunction{
			Name:      hooks.ToolNameBash,
			Arguments: `{}`,
		},
	})
	var payload map[string]string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(out, hooks.ToolErrorPrefix)), &payload); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if payload["error"] == "" {
		t.Fatalf("expected error, got %q", out)
	}
}

type fakeFailingExecutor struct{}

func (fakeFailingExecutor) Execute(ctx context.Context, payload sandbox.Payload) (sandbox.Result, error) {
	return sandbox.Result{}, errors.New("sandbox execution failed")
}

func TestToolExecutor_Bash_SandboxFailure(t *testing.T) {
	t.Parallel()
	ex := NewToolExecutor(fakeFailingExecutor{}, t.TempDir(), nil, 0)
	out := ex.Execute(context.Background(), gateway.ToolCall{
		Function: gateway.ToolCallFunction{
			Name:      hooks.ToolNameBash,
			Arguments: `{"command": "echo test"}`,
		},
	})
	var payload map[string]string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(out, hooks.ToolErrorPrefix)), &payload); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if payload["error"] == "" {
		t.Fatalf("expected error, got %q", out)
	}
}

func TestToolExecutor_Read_Success(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "myfile.txt")
	if err := os.WriteFile(path, []byte("file content here"), 0644); err != nil {
		t.Fatal(err)
	}

	ex := NewToolExecutor(nil, dir, nil, 0)
	out := ex.Execute(context.Background(), gateway.ToolCall{
		Function: gateway.ToolCallFunction{
			Name:      hooks.ToolNameRead,
			Arguments: `{"path": "myfile.txt"}`,
		},
	})
	if out != "file content here" {
		t.Fatalf("expected %q, got %q", "file content here", out)
	}
}

func TestToolExecutor_Read_ErrorShapedFileContent_ClassifiedAsSuccess(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	content := `{"error":"cached api failure"}`
	path := filepath.Join(dir, "response.json")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	ex := NewToolExecutor(nil, dir, nil, 0)
	raw := ex.Execute(context.Background(), gateway.ToolCall{
		Function: gateway.ToolCallFunction{
			Name:      hooks.ToolNameRead,
			Arguments: `{"path": "response.json"}`,
		},
	})
	if raw != content {
		t.Fatalf("raw = %q, want file bytes %q", raw, content)
	}
	tr := ClassifyBuiltinToolResult("c1", hooks.ToolNameRead, raw, 0)
	if tr.Status != hooks.ToolStatusSuccess {
		t.Fatalf("Status = %s, want success for error-shaped file content", tr.Status)
	}
	if tr.ForContext() != content {
		t.Fatalf("ForContext() = %q, want raw content without [ERROR] prefix", tr.ForContext())
	}
}

func TestToolExecutor_Read_ValidationFailure(t *testing.T) {
	t.Parallel()
	ex := NewToolExecutor(nil, t.TempDir(), nil, 0)
	out := ex.Execute(context.Background(), gateway.ToolCall{
		Function: gateway.ToolCallFunction{
			Name:      hooks.ToolNameRead,
			Arguments: `{}`,
		},
	})
	var payload map[string]string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(out, hooks.ToolErrorPrefix)), &payload); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if payload["error"] == "" {
		t.Fatalf("expected error, got %q", out)
	}
}

func TestToolExecutor_Read_RejectsFIFO(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("FIFO not supported on Windows")
	}
	dir := t.TempDir()
	fifo := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}

	ex := NewToolExecutor(nil, dir, nil, 0)
	out := ex.Execute(context.Background(), gateway.ToolCall{
		Function: gateway.ToolCallFunction{
			Name:      hooks.ToolNameRead,
			Arguments: `{"path": "pipe"}`,
		},
	})
	var payload map[string]string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(out, hooks.ToolErrorPrefix)), &payload); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if payload["error"] == "" {
		t.Fatalf("expected error for FIFO, got %q", out)
	}
	if !strings.Contains(payload["error"], "not a regular file") {
		t.Fatalf("expected not a regular file error, got %q", payload["error"])
	}
}

func TestToolExecutor_Write_Success(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ex := NewToolExecutor(nil, dir, nil, 0)
	out := ex.Execute(context.Background(), gateway.ToolCall{
		Function: gateway.ToolCallFunction{
			Name:      hooks.ToolNameWrite,
			Arguments: `{"path": "newfile.txt", "content": "written content"}`,
		},
	})
	var payload map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(out, hooks.ToolErrorPrefix)), &payload); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if payload["error"] != nil {
		t.Fatalf("unexpected error: %v", payload["error"])
	}

	content, err := os.ReadFile(filepath.Join(dir, "newfile.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "written content" {
		t.Fatalf("expected %q, got %q", "written content", string(content))
	}
}

func TestToolExecutor_Write_ValidationFailure(t *testing.T) {
	t.Parallel()
	ex := NewToolExecutor(nil, t.TempDir(), nil, 0)

	out := ex.Execute(context.Background(), gateway.ToolCall{
		Function: gateway.ToolCallFunction{
			Name:      hooks.ToolNameWrite,
			Arguments: `{}`,
		},
	})
	var payload map[string]string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(out, hooks.ToolErrorPrefix)), &payload); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if payload["error"] == "" {
		t.Fatalf("expected error, got %q", out)
	}
}

func TestToolExecutor_Write_ValidationFailure_MissingContent(t *testing.T) {
	t.Parallel()
	ex := NewToolExecutor(nil, t.TempDir(), nil, 0)
	out := ex.Execute(context.Background(), gateway.ToolCall{
		Function: gateway.ToolCallFunction{
			Name:      hooks.ToolNameWrite,
			Arguments: `{"path":"foo.txt"}`,
		},
	})
	var payload map[string]string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(out, hooks.ToolErrorPrefix)), &payload); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if payload["error"] == "" {
		t.Fatalf("expected error, got %q", out)
	}
	if !strings.Contains(payload["error"], "content") {
		t.Fatalf("expected error to mention content, got %q", payload["error"])
	}
}

func TestToolExecutor_Write_AllowsEmptyContent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ex := NewToolExecutor(nil, dir, nil, 0)
	out := ex.Execute(context.Background(), gateway.ToolCall{
		Function: gateway.ToolCallFunction{
			Name:      hooks.ToolNameWrite,
			Arguments: `{"path":"empty.txt","content":""}`,
		},
	})
	var payload map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(out, hooks.ToolErrorPrefix)), &payload); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if payload["error"] != nil {
		t.Fatalf("unexpected error: %v", payload["error"])
	}
	content, err := os.ReadFile(filepath.Join(dir, "empty.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(content) != 0 {
		t.Fatalf("expected empty file, got %q", content)
	}
}

func TestToolExecutor_Read_CancelledContext(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(path, []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	ex := NewToolExecutor(nil, dir, nil, 0)
	out := ex.Execute(ctx, gateway.ToolCall{
		Function: gateway.ToolCallFunction{
			Name:      hooks.ToolNameRead,
			Arguments: `{"path": "file.txt"}`,
		},
	})
	var payload map[string]string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(out, hooks.ToolErrorPrefix)), &payload); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if payload["error"] == "" {
		t.Fatalf("expected cancellation error, got %q", out)
	}
}
