// Command agenth is a minimal agent: give it a prompt or a file, or start it
// with neither and let a parent process drive it over ACP.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	acp "github.com/coder/acp-go-sdk"

	"agenth/internal/agent"
)

const usage = `agenth - a minimal agent with MCP and ACP support

Usage:
  agenth -p "prompt"    do one task, print the result and exit
  agenth -f task.md     same, with the prompt read from a file
  agenth                serve ACP on stdin/stdout for a parent process

Options:
  -C dir        working directory for -p and -f (default ".")
  -mcp file     JSON file with "mcpServers" to connect
  -h            show this help

Environment:
  AGENTH_MODEL      model name (required)
  AGENTH_API_KEY    key for the model API, if it needs one
  AGENTH_BASE_URL   OpenAI-compatible API (default https://api.openai.com/v1)

With -p and -f, commands run without asking. Over ACP, the parent is asked first.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Print(usage)
			return
		}
		status("error: %v", err)
		stop()
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("agenth", flag.ContinueOnError)
	flags.SetOutput(io.Discard) // main prints errors and help
	prompt := flags.String("p", "", "")
	file := flags.String("f", "", "")
	dir := flags.String("C", ".", "")
	mcpFile := flags.String("mcp", "", "")
	if err := flags.Parse(args); err != nil {
		return err
	}
	set := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { set[f.Name] = true })
	switch {
	case flags.NArg() > 0:
		return fmt.Errorf("unexpected argument %q (see agenth -h)", flags.Arg(0))
	case set["p"] && set["f"]:
		return errors.New("use -p or -f, not both")
	}

	llm := agent.LLM{BaseURL: os.Getenv("AGENTH_BASE_URL"), APIKey: os.Getenv("AGENTH_API_KEY"), Model: os.Getenv("AGENTH_MODEL")}
	if llm.BaseURL == "" {
		llm.BaseURL = "https://api.openai.com/v1"
	}
	if llm.Model == "" {
		return errors.New("AGENTH_MODEL is not set (see agenth -h)")
	}
	var servers []acp.McpServer
	if *mcpFile != "" {
		var err error
		if servers, err = agent.LoadMCPConfig(*mcpFile); err != nil {
			return err
		}
	}

	if !set["p"] && !set["f"] {
		if set["C"] {
			return errors.New("-C needs -p or -f: over ACP the parent picks the directory")
		}
		status("ready, waiting for ACP on stdin (model %s)", llm.Model)
		agent.ServeACP(ctx, llm, servers, os.Stdin, os.Stdout)
		return nil
	}
	if set["f"] {
		data, err := os.ReadFile(*file)
		if err != nil {
			return err
		}
		*prompt = string(data)
	}
	if strings.TrimSpace(*prompt) == "" {
		return errors.New("the prompt is empty")
	}
	return runOnce(ctx, llm, *dir, servers, *prompt)
}

func runOnce(ctx context.Context, llm agent.LLM, dir string, servers []acp.McpServer, prompt string) error {
	s, err := agent.NewSession(ctx, llm, dir, servers)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	status("working (model %s)", llm.Model)
	reply, err := s.Run(ctx, prompt, agent.Observer{})
	if reply != "" {
		fmt.Println(reply)
	}
	if err != nil {
		return err
	}
	status("done (%d turns, %d tokens)", s.Turns, s.Tokens)
	return nil
}

func status(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "agenth: "+format+"\n", args...)
}
