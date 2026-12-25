# How agenth behaves

## Model

- **Model:** any API with an OpenAI-compatible `/chat/completions` endpoint and
  tool calling.
- **Streaming:** replies are streamed, only to notice a model that hangs: each one is
  shown and used once it is complete. An API that ignores or refuses streaming still works.
- **Context:** old tool results are dropped once the history passes about
  `context_tokens` in the profile, or `AGENTH_CONTEXT_TOKENS` (default 100000).
  If that is not enough, the results of the latest turn are cut in the middle. Set it
  below your model's context size. If the API still says the history is too long,
  agenth shortens it and asks again.
- **Thinking:** a model's thinking is sent back with the history, as some APIs
  require. It counts towards the context.

## Tools and MCP

- **Tools:** `bash`, `read_file`, `write_file`, `edit_file`, plus those of the MCP servers.
  `edit_file` takes files of up to 10 MB. A call to one of these four with an argument
  that it does not have is refused, so that the model does not take it as done.
- **MCP:** stdio and streamable HTTP servers, from `-mcp file.json` (the usual
  `{"mcpServers": {...}}` format) or from the ACP parent in `session/new`.
- **MCP failures:** a server that does not start ends the session, so that a task never
  runs without its tools. One that ends later is started again. The call it ended in
  is not repeated, as it may have done its work.
- **Background commands:** over ACP and with `-no-sandbox`, what a command leaves running
  is stopped when the session ends, even if it used `setsid` or agenth was killed with
  `kill -9`. Only a process that also cleared its environment is missed, and on macOS
  one that left its process group. In the sandbox it ends with the command.
- **Limits for commands:** each process of a command may use 4 GiB of private
  memory (`ulimit -Sd`, which leaves out shared memory and mapped files), and all together about 4096 processes and threads more than already run
  (`ulimit -Su`), with and without the sandbox. A lower limit that is already set stays.
  If a command fails and its output looks like one of these limits, the model is told so,
  and how to raise it. They are for accidents: a command can raise them, and many
  processes together can still use up the memory.
- **Project instructions:** `AGENTS.md` in the working directory is added to the
  system prompt.
- **Environment:** commands see only basic variables such as `PATH` and `HOME`,
  so tokens in your shell stay out. Name others they need in `AGENTH_PASS_ENV`,
  for example `JAVA_HOME,GOPROXY`. MCP servers get everything except
  `AGENTH_API_KEY`, plus what their own `env` sets.

## ACP

- **ACP:** the parent sends prompts, gets the text, thinking and tool calls as
  updates, and can cancel. A prompt sent while another runs waits for it. The parent is
  asked before every tool except `read_file`. Each prompt reports its token
  usage, if the model API does. If it fails, the usage is in the error's `data.usage`.

## Limits

- **Limits:** a run stops after 100 turns, when the same calls give the same
  results 3 times in a row, when it keeps going back to earlier calls that give the
  same results, or when every tool call fails for 10 turns in a row. For the last two
  the model is warned after 5. Going back to a call after a file changed is not a
  repeat, and neither is a command with `sleep`, so work and waiting go on.
  An MCP call may take 5 minutes.
- **Turn limit:** after turn 100 the model gets one more request, to say what is done and
  what is left. No tool runs then. The run still counts as failed: the exit code is 1, and
  over ACP the stop reason is `max_turn_requests`. There is no summary if the token budget
  is used up or that request fails.
- **Token budget:** `run_tokens` in the profile, or `AGENTH_RUN_TOKENS`, stops a run
  before the next request once it has used that many tokens, input included. There
  is no limit by default, and no effect if the API reports no usage.
- **Time budget:** `run_seconds` in the profile, or `AGENTH_RUN_SECONDS`, stops a run
  after that time, also in the middle of a model request, a command or an MCP call. The
  time the parent takes to allow a call counts too. Over ACP each prompt has its own
  budget, and the stop reason is `max_turn_requests`. There is no limit by default.
- **Silent model:** a request is made again after 4 minutes without any data from the API,
  up to 4 times in all. For a model on this machine or in a private network it is 10
  minutes, as a slow one is silent while it reads a long prompt. Such a model is one whose
  `base_url` has a private address, a name without a dot, or one that ends in `.local` or
  `.internal`. An API that refused to stream also gets 10 minutes, as it sends nothing until
  its reply is complete. Comments that only keep the connection open do not count as data. A reply
  that keeps coming may take 30 minutes.
- **Rate limits:** a 429 is retried for about a minute, or as `Retry-After` says.
  If that is over 5 minutes, the run fails at once.

## Failures

- **Cut replies:** if a reply reaches the output token limit, none of its tool
  calls run, as one could hold half a file. The model is told to make smaller calls.
- **Broken replies:** a reply that holds an error, breaks off, or is not JSON at all, is tried again,
  like a server error. Each retry is shown on stderr, and over ACP as a thought. A reply
  that a content filter stopped ends the run (`refusal` over ACP), and the session
  forgets that prompt. Files it changed stay changed, and the model is told so in the
  next prompt.
- **Failed commands:** if the last command failed when the model says it is done,
  it is sent back once to fix that or explain it. If the last command still
  failed after that, the reply is printed but the exit code is 1. Over ACP, a last
  message says so. A command that ends in a pipe to `head`, `tail`, `tee` or `cat`
  counts as failed if an earlier part of that pipe did.
- **Nothing done:** an empty answer is a failure. With `-require-change`, so is a
  run after which no file in the working directory has changed (`.git` does not
  count, but files that commands generate do). A `chmod` that
  changes nothing can count as a change once per file.
