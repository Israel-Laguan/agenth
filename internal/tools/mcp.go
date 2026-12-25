package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const mcpConnectTimeout = 30 * time.Second

var mcpCallTimeout = 5 * time.Minute // changed in tests

// LoadMCPConfig reads the usual {"mcpServers": {"name": {...}}} JSON file.
func LoadMCPConfig(path string) ([]acp.McpServer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg struct {
		Servers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var out []acp.McpServer
	for _, name := range slices.Sorted(maps.Keys(cfg.Servers)) {
		c := cfg.Servers[name]
		switch {
		case c.Command != "" && c.URL == "":
			s := &acp.McpServerStdio{Name: name, Command: c.Command, Args: c.Args}
			for k, v := range c.Env {
				s.Env = append(s.Env, acp.EnvVariable{Name: k, Value: v})
			}
			out = append(out, acp.McpServer{Stdio: s})
		case c.URL != "" && c.Command == "":
			s := &acp.McpServerHttpInline{Name: name, Url: c.URL}
			for k, v := range c.Headers {
				s.Headers = append(s.Headers, acp.HttpHeader{Name: k, Value: v})
			}
			out = append(out, acp.McpServer{Http: s})
		default:
			return nil, fmt.Errorf("%s: server %q needs either command or url", path, name)
		}
	}
	return out, nil
}

// mcpServer is a connection that can be made again.
type mcpServer struct {
	config    acp.McpServer
	dir, mark string
	name      string
	version   string // of agenth
	conn      *mcp.ClientSession
	ended     chan struct{} // closed once conn has ended
	stop      func()        // ends the server and what it started
	stderr    tailBuffer
}

func (m *mcpServer) connect(ctx context.Context) error {
	var transport mcp.Transport
	stop := func() {}
	ctx, cancel := context.WithTimeoutCause(ctx, mcpConnectTimeout, fmt.Errorf("no answer after %s", mcpConnectTimeout))
	defer cancel()
	switch {
	case m.config.Stdio != nil:
		server := m.config.Stdio
		m.name = server.Name
		life, kill := context.WithCancel(context.Background())
		cmd := exec.CommandContext(life, server.Command, server.Args...)
		// Own process group, so what the server started ends with it.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = 2 * time.Second
		defer context.AfterFunc(ctx, kill)()
		cmd.Dir = m.dir
		cmd.Env = childEnv()
		for _, e := range server.Env {
			cmd.Env = append(cmd.Env, e.Name+"="+e.Value)
		}
		cmd.Env = append(cmd.Env, m.mark) // last, as the last one counts
		cmd.Stderr = &m.stderr
		held := &heldTransport{CommandTransport: mcp.CommandTransport{Command: cmd}, end: func() {}}
		stop = func() {
			kill()
			held.end()
		}
		transport = held
	case m.config.Http != nil:
		server := m.config.Http
		m.name = server.Name
		client := &http.Client{Transport: headerTransport(server.Headers)}
		transport = &mcp.StreamableClientTransport{Endpoint: server.Url, HTTPClient: client}
	default:
		return errors.New("unsupported MCP transport: use stdio or http")
	}

	client := mcp.NewClient(&mcp.Implementation{Name: "agenth", Version: m.version}, nil)
	// From 2026-07-28 on, the SDK asks something first that some servers do not
	// know and never answer.
	conn, err := client.Connect(ctx, transport, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if ctx.Err() == context.DeadlineExceeded {
		err = context.Cause(ctx)
	}
	if err != nil {
		stop()
		return fmt.Errorf("MCP server %q: %w %s", m.name, err, strings.TrimSpace(m.stderr.String()))
	}
	ended := make(chan struct{})
	go func() {
		_ = conn.Wait()
		close(ended)
	}()
	m.conn, m.stop, m.ended = conn, stop, ended
	return nil
}

// heldTransport holds the server's process group from its start, as the SDK
// waits for a server that ends, which would free the group's number.
type heldTransport struct {
	mcp.CommandTransport
	end func() // kills the group
}

func (t *heldTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.CommandTransport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	group := t.Command.Process.Pid
	end := holdGroup(group)
	if end == nil {
		_ = syscall.Kill(-group, syscall.SIGKILL) // before Close, which frees the number
		_ = conn.Close()
		return nil, errors.New("agenth cannot start a process to keep track of it")
	}
	t.end = end
	return conn, nil
}

func (m *mcpServer) close() error {
	defer func() { m.stop = func() {} }() // its process number may be used again
	defer m.stop()
	return m.conn.Close()
}

// call restarts a server that has ended, but never repeats a call, as the
// server may have done its work already.
func (m *mcpServer) call(ctx context.Context, tool string, args json.RawMessage) (string, error) {
	restart := func() error {
		_ = m.close()
		if err := m.connect(ctx); err != nil {
			return fmt.Errorf("it ended, and starting it again failed: %w", err)
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	select {
	case <-m.ended:
		if err := restart(); err != nil {
			return "", err
		}
	default:
	}
	out, err := callMCP(ctx, m.conn, tool, args)
	if ctx.Err() == nil && (errors.Is(err, mcp.ErrConnectionClosed) || errors.Is(err, mcp.ErrSessionMissing)) {
		if err := restart(); err != nil {
			return "", err
		}
		err = fmt.Errorf("%w. The connection is open again, but this call was not repeated, as it may have done its work", err)
	}
	if log := strings.TrimSpace(m.stderr.String()); log != "" && errors.Is(err, errNoResult) {
		err = fmt.Errorf("%w; its last messages: %s", err, log[max(0, len(log)-500):])
	}
	return out, err
}

// addMCP connects one server and adds its tools to the set.
func (s *Set) addMCP(ctx context.Context, dir, mark string, server acp.McpServer) error {
	m := &mcpServer{config: server, dir: dir, mark: mark, version: s.version}
	if err := m.connect(ctx); err != nil {
		return err
	}
	s.closers = append(s.closers, m.close)
	ctx, cancel := context.WithTimeout(ctx, mcpConnectTimeout)
	defer cancel()
	for t, err := range m.conn.Tools(ctx, nil) {
		if err != nil {
			return fmt.Errorf("MCP server %q: list tools: %w", m.name, err)
		}
		tool := Tool{
			Name:        toolName(m.name, t.Name),
			Title:       m.name + "__" + t.Name,
			Description: t.Description,
			Schema:      t.InputSchema,
			Kind:        acp.ToolKindOther,
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				return m.call(ctx, t.Name, args)
			},
		}
		if slices.ContainsFunc(s.List, func(have Tool) bool { return have.Name == tool.Name }) {
			return fmt.Errorf("MCP server %q: duplicate tool name %q", m.name, tool.Name)
		}
		s.List = append(s.List, tool)
	}
	return nil
}

var notToolName = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// toolName fits server and tool into the names model APIs accept.
func toolName(server, tool string) string {
	name := notToolName.ReplaceAllString(server+"__"+tool, "_")
	return name[:min(len(name), 64)]
}

// errNoResult means the server could not be asked, or did not answer.
var errNoResult = errors.New("MCP server failed")

func callMCP(ctx context.Context, conn *mcp.ClientSession, name string, args json.RawMessage) (string, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, mcpCallTimeout, fmt.Errorf("no answer after %s", mcpCallTimeout))
	defer cancel()
	res, err := conn.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			err = context.Cause(ctx)
		}
		return "", fmt.Errorf("%w: %w", errNoResult, err)
	}
	var out tailBuffer
	for _, c := range res.Content {
		if text, ok := c.(*mcp.TextContent); ok {
			fmt.Fprintln(&out, text.Text)
		} else {
			fmt.Fprintf(&out, "[%T not shown]\n", c)
		}
	}
	if len(res.Content) == 0 && res.StructuredContent != nil {
		if err := json.NewEncoder(&out).Encode(res.StructuredContent); err != nil {
			return "", err
		}
	}
	if res.IsError {
		return out.String(), errors.New("the tool reported a failure")
	}
	return out.String(), nil
}

type headerTransport []acp.HttpHeader

func (h headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for _, kv := range h {
		req.Header.Set(kv.Name, kv.Value)
	}
	return http.DefaultTransport.RoundTrip(req)
}
