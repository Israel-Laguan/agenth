# agenth

A minimal agent in Go with MCP and ACP support. There is no terminal UI: you
give it a task when it starts, or a parent process gives it orders over ACP.

```sh
go install ./cmd/agenth

export AGENTH_MODEL=your-model
export AGENTH_API_KEY=your-key                    # if the API needs one
export AGENTH_BASE_URL=http://localhost:11434/v1  # default: https://api.openai.com/v1

agenth -p "add a test for the parser"   # one task from a prompt
agenth -f task.md                       # one task from a file
agenth                                  # no task: serve ACP on stdin/stdout
```

The result goes to stdout. Status and errors go to stderr, and a failure exits
with code 1. `agenth -h` lists the options.

- **Model:** any API with an OpenAI-compatible `/chat/completions` endpoint and
  tool calling.
- **Tools:** `bash`, `read_file`, `write_file`, plus those of the MCP servers.
- **MCP:** stdio and streamable HTTP servers, from `-mcp file.json` (the usual
  `{"mcpServers": {...}}` format) or from the ACP parent in `session/new`.
- **ACP:** the parent sends prompts, gets the text and tool calls as updates,
  and can cancel. It is asked before every tool except `read_file`.

**Safety:** with `-p` and `-f` every tool runs without asking, with your user's
rights. The file tools stay inside the working directory, but `bash` and MCP
servers are not sandboxed. Use a container for work you do not trust.

Runs on Linux and macOS.

## History

This repository began as a snapshot of the harness from
[agentd](https://github.com/Israel-Laguan/agentd), which could not build
without it. That code is in the git history (`dd8b152`). `docs/` and `backlog/`
still describe the old harness, not this agent.
