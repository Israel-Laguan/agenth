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
- **Tools:** `bash`, `read_file`, `write_file`, `edit_file`, plus those of the MCP servers.
- **MCP:** stdio and streamable HTTP servers, from `-mcp file.json` (the usual
  `{"mcpServers": {...}}` format) or from the ACP parent in `session/new`.
- **ACP:** the parent sends prompts, gets the text and tool calls as updates,
  and can cancel. It is asked before every tool except `read_file`.

- **Limits:** a run stops after 100 turns, or when the same calls give the same
  results 3 times in a row, or when every tool call fails for 10 turns in a row
  (the model is warned after 5). An MCP call may take 5 minutes. Old tool results are dropped once the history passes
  about `AGENTH_CONTEXT_TOKENS` (default 100000); set it below your model's
  context size.
- **Failed commands:** if the last command failed when the model says it is done,
  it is sent back once to fix that or explain it. If the last command still
  failed after that, the reply is printed but the exit code is 1.
- **Nothing done:** an empty answer is a failure. With `-require-change`, so is a
  run after which no file in the working directory has changed (`.git` does not
  count, but files that commands generate do).
- **Rate limits:** a 429 is retried for about a minute, or as `Retry-After` says.
  If that is over 5 minutes, the run fails at once.
- **Project instructions:** `AGENTS.md` in the working directory is added to the
  system prompt.
- **Environment:** commands see only basic variables such as `PATH` and `HOME`,
  so tokens in your shell stay out. Name others they need in `AGENTH_PASS_ENV`,
  for example `JAVA_HOME,GOPROXY`. MCP servers get everything except
  `AGENTH_API_KEY`.

## Safety

With `-p` and `-f` nobody approves commands, so `bash` runs in a
[bubblewrap](https://github.com/containers/bubblewrap) sandbox (Linux):

- It can write only to the working directory and a private `/tmp`. It can read
  the rest of the disk, so your toolchains work.
- It has no network. `-net` allows it, for tasks that download packages; a
  command could then also send out files it can read.
- If the sandbox cannot run, agenth stops. `-no-sandbox` runs commands with your
  user's full rights, for example inside a container or on macOS.

The sandbox does not cover:

- ACP sessions, where the parent approves each call.
- MCP servers.
- Secrets in files `bash` can read, such as `~/.aws`: what it prints goes to the
  model. Without the sandbox, a command can also find hidden variables.
- Files changed in the working directory, such as build scripts or `.git/hooks`,
  when you run them yourself later.
- Local services that listen on a socket file outside `/run` and `/tmp`.

Runs on Linux. It also compiles for macOS, but is not tested there.

## History

This repository began as a snapshot of the harness from
[agentd](https://github.com/Israel-Laguan/agentd), which could not build
without it. That code and its docs are in the git history (`dd8b152`).
