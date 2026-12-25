// Package cmd is the command line of agenth.
package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	acp "github.com/coder/acp-go-sdk"

	"github.com/Israel-Laguan/agenth/internal/acpserver"
	"github.com/Israel-Laguan/agenth/internal/agent"
	"github.com/Israel-Laguan/agenth/internal/llm"
	"github.com/Israel-Laguan/agenth/internal/tools"
)

const usage = `agenth - a minimal agent with MCP and ACP support

Usage:
  agenth -p "prompt"    do one task, print the result and exit
  agenth -f task.md     same, with the prompt read from a file
  agenth                serve ACP on stdin/stdout for a parent process

Options:
  -profile name use this profile from ~/.agenth/config.json for the model; the
                AGENTH_ variables marked * are then ignored
  -model name   model to use, instead of the profile's or AGENTH_MODEL; with
                -profile, also a name under the profile's "models"
  -C dir        working directory for -p and -f (default ".")
  -mcp file     JSON file with "mcpServers" to connect
  -net          give sandboxed commands network access
  -no-sandbox   run commands without the sandbox, with all your rights; bubblewrap
                is then not needed
  -require-change
                fail if no file in the working directory was changed
  -version      show the version
  -h            show this help

Environment:
  AGENTH_MODEL *    model name (required without -profile or -model)
  AGENTH_API_KEY *  key for the model API, if it needs one
  AGENTH_BASE_URL * OpenAI-compatible API (default https://api.openai.com/v1)
  AGENTH_CONTEXT_TOKENS *
                    drop old tool results past about this size (default 100000)
  AGENTH_RUN_TOKENS *
                    stop a run once it has used this many tokens (default: no limit)
  AGENTH_RUN_SECONDS *
                    stop a run after this many seconds (default: no limit)
  AGENTH_PASS_ENV   more variables commands may see, as A,B (others are hidden)

With -p and -f, commands run without asking, in a bubblewrap sandbox (Linux):
they can only write to the working directory and a private /tmp, with no network.
This needs the bubblewrap package (bwrap); without it agenth stops.
Over ACP there is no sandbox, and the parent is asked first.
`

// Main runs agenth with the arguments of the process, and exits if it fails.
func Main() {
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
	profile := flags.String("profile", "", "")
	model := flags.String("model", "", "")
	file := flags.String("f", "", "")
	dir := flags.String("C", ".", "")
	net := flags.Bool("net", false, "")
	noSandbox := flags.Bool("no-sandbox", false, "")
	requireChange := flags.Bool("require-change", false, "")
	showVersion := flags.Bool("version", false, "")
	mcpFile := flags.String("mcp", "", "")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		fmt.Println("agenth", version)
		return nil
	}
	set := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { set[f.Name] = true })
	switch {
	case flags.NArg() > 0:
		return fmt.Errorf("unexpected argument %q (see agenth -h)", flags.Arg(0))
	case set["p"] && set["f"]:
		return errors.New("use -p or -f, not both")
	case *net && *noSandbox:
		return errors.New("-net is for the sandbox, so it cannot go with -no-sandbox")
	}

	for _, kv := range os.Environ() { // AGENTH_SESSION is there when another agenth runs this one
		name, value, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "AGENTH_") && value != "" && name != "AGENTH_SESSION" && !slices.Contains(strings.Fields(usage), name) {
			status("%s is not a variable agenth knows, so it is ignored (see agenth -h)", name)
		}
	}

	var client llm.Client
	var err error
	if set["profile"] {
		var note string
		if client, note, err = loadProfile(*profile, *model); note != "" {
			status("%s", note)
		}
	} else {
		client, err = envLLM()
		client.Model = cmp.Or(*model, client.Model)
	}
	if err != nil {
		return err
	}
	client.BaseURL = cmp.Or(client.BaseURL, defaultBaseURL)
	client.ContextTokens = cmp.Or(client.ContextTokens, defaultContextTokens)
	if client.Model == "" {
		return errors.New("no model: set it in the profile, with -model or in AGENTH_MODEL (see agenth -h)")
	}
	var servers []acp.McpServer
	if *mcpFile != "" {
		if servers, err = tools.LoadMCPConfig(*mcpFile); err != nil {
			return err
		}
	}

	if !set["p"] && !set["f"] {
		if set["C"] {
			return errors.New("-C needs -p or -f: over ACP the parent picks the directory")
		}
		if set["net"] || set["no-sandbox"] {
			return errors.New("-net and -no-sandbox need -p or -f: over ACP there is no sandbox")
		}
		if set["require-change"] {
			return errors.New("-require-change needs -p or -f")
		}
		status("ready, waiting for ACP on stdin (model %s)", describe(client))
		acpserver.Serve(ctx, client, servers, version, os.Stdin, os.Stdout)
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
	keyFile, _ := configPath() // without a home it is relative, and need not exist
	if keyFile, err = filepath.Abs(keyFile); err != nil {
		return err
	}
	return runOnce(ctx, client, agent.Options{
		Dir: *dir, Servers: servers, Version: version, RequireChange: *requireChange,
		Sandbox: !*noSandbox, Net: *net, KeyFile: keyFile,
	}, *prompt)
}

func envLLM() (llm.Client, error) {
	client := llm.Client{BaseURL: os.Getenv("AGENTH_BASE_URL"), APIKey: os.Getenv("AGENTH_API_KEY"), Model: os.Getenv("AGENTH_MODEL")}
	seconds := 0
	for name, to := range map[string]*int{
		"AGENTH_CONTEXT_TOKENS": &client.ContextTokens, "AGENTH_RUN_TOKENS": &client.RunTokens, "AGENTH_RUN_SECONDS": &seconds,
	} {
		v := os.Getenv(name)
		if v == "" {
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return client, fmt.Errorf("%s must be a positive number, not %q", name, v)
		}
		*to = n
	}
	client.RunTime = time.Duration(seconds) * time.Second
	return client, nil
}

func runOnce(ctx context.Context, client llm.Client, opts agent.Options, prompt string) error {
	s, err := agent.NewSession(ctx, client, opts)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	status("working (model %s)", describe(client))
	reply, err := s.Run(ctx, prompt, runLog(client.APIKey, status))
	if reply != "" {
		fmt.Println(reply)
	}
	if err != nil {
		status("failed (%d turns, %d tokens)", s.Turns, s.Tokens)
		return err
	}
	status("done (%d turns, %d tokens)", s.Turns, s.Tokens)
	return nil
}

// describe shows the params too, as an API may ignore a misspelled one in silence.
func describe(client llm.Client) string {
	if len(client.Params) == 0 {
		return client.Model
	}
	params, _ := json.Marshal(client.Params) // it was read as JSON
	return fmt.Sprintf("%s, params %s", client.Model, params)
}

// status writes one line. Text from a model, a server or an API cannot fake
// another line or control the terminal.
func status(format string, args ...any) {
	var line strings.Builder
	for _, r := range fmt.Sprintf(format, args...) {
		if unicode.IsPrint(r) {
			line.WriteRune(r)
		} else {
			line.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
		}
	}
	fmt.Fprintf(os.Stderr, "agenth: %s\n", line.String())
}
