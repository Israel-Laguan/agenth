package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPServerThatCannotBeHeldIsRefused(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("needs bash")
	}
	s, dir := newSet(t)
	t.Setenv("PATH", t.TempDir())
	cmd := exec.Command(bash, "-c", "read -r _")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if _, err := (&heldTransport{CommandTransport: mcp.CommandTransport{Command: cmd}}).Connect(context.Background()); err == nil || cmd.ProcessState == nil {
		t.Errorf("err %v, server %v", err, cmd.ProcessState)
	}
	err = s.addMCP(context.Background(), dir, "", acp.McpServer{Stdio: &acp.McpServerStdio{Name: "m", Command: bash, Args: []string{"-c", "read -r _"}}})
	if err == nil || !strings.Contains(err.Error(), "keep track") {
		t.Errorf("err %v", err)
	}
}

// The SDK waits for a server that fails to start, before agenth stops its group.
func TestMCPServerKeepsItsNumberFromTheStart(t *testing.T) {
	needsProc(t)
	cmd := exec.Command("bash", "-c", "exit 1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	held := &heldTransport{CommandTransport: mcp.CommandTransport{Command: cmd}}
	conn, err := held.Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if cmd.ProcessState == nil || syscall.Kill(-cmd.Process.Pid, 0) != nil {
		t.Errorf("waited for: %v, and the number is free", cmd.ProcessState)
	}
	held.end()
	if syscall.Kill(-cmd.Process.Pid, 0) == nil {
		t.Error("the number is still held after the end")
	}

	s, dir := newSet(t)
	server := &acp.McpServerStdio{Name: "m", Command: "bash", Args: []string{"-c", "sleep 60 >/dev/null 2>&1 & echo $! > pid; exit 1"}}
	if err := s.addMCP(context.Background(), dir, "", acp.McpServer{Stdio: server}); err == nil {
		t.Error("connected")
	}
	pid, err := os.ReadFile(filepath.Join(dir, "pid"))
	for i := 0; alive(strings.TrimSpace(string(pid))) && i < 100; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || alive(strings.TrimSpace(string(pid))) {
		t.Errorf("the child of the server is alive, %v", err)
	}
}

func TestHangingMCPServerEndsWithItsChildren(t *testing.T) {
	needsProc(t)
	s, dir := newSet(t)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(500*time.Millisecond, cancel)
	server := &acp.McpServerStdio{Name: "m", Command: "bash", Args: []string{"-c", "sleep 60 & echo $! > pid; wait"}}
	if err := s.addMCP(ctx, dir, "", acp.McpServer{Stdio: server}); err == nil {
		t.Fatal("connected")
	}
	pid, err := os.ReadFile(filepath.Join(dir, "pid"))
	for i := 0; alive(strings.TrimSpace(string(pid))) && i < 100; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || alive(strings.TrimSpace(string(pid))) {
		t.Errorf("the child of the server is alive, %v", err)
	}
}

// A server's own environment cannot take the session's mark away.
func TestMCPServerKeepsTheMark(t *testing.T) {
	s, dir := newSet(t)
	env := []acp.EnvVariable{{Name: "AGENTH_SESSION", Value: "other"}}
	server := &acp.McpServerStdio{Name: "m", Command: "bash", Args: []string{"-c", "echo $AGENTH_SESSION > mark"}, Env: env}
	_ = s.addMCP(context.Background(), dir, "AGENTH_SESSION=mine", acp.McpServer{Stdio: server})
	if got, err := os.ReadFile(filepath.Join(dir, "mark")); string(got) != "mine\n" {
		t.Errorf("mark %q, %v", got, err)
	}
}

func TestMCPCallTimesOut(t *testing.T) {
	defer func(d time.Duration) { mcpCallTimeout = d }(mcpCallTimeout)
	mcpCallTimeout = 100 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	server := mcp.NewServer(&mcp.Implementation{Name: "slow", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "hang"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		<-ctx.Done() // ignores its own cancellation, as a stuck server would
		return nil, nil, ctx.Err()
	})
	here, there := mcp.NewInMemoryTransports()
	if _, err := server.Connect(ctx, there, nil); err != nil {
		t.Fatal(err)
	}
	conn, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, here, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callMCP(ctx, conn, "hang", []byte("{}")); err == nil || !strings.Contains(err.Error(), "no answer after 100ms") {
		t.Errorf("err %v", err)
	}
}

func newSet(t *testing.T) (*Set, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	s, err := New(context.Background(), root, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, dir
}
