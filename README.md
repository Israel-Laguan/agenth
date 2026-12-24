# agenth

A minimal coding agent in Go: one static binary, any OpenAI-compatible model,
MCP tools, and no terminal UI. It has two uses:

- **On its own:** give it one task, and it prints the result and exits.
- **Under a parent process, over ACP:** its main purpose is to be an agent that
  [agentd](https://github.com/Israel-Laguan/agentd) runs its tasks on.

## Status

Version 0.1.0 is the first one meant for agentd. agentd needs no code change to
run it: a binary, a profile and an adapter file are enough.

| Part | State |
| --- | --- |
| Tasks, permission prompts, agentd's tools, token usage | Work in agentd's jail |
| Profiles, one per kind of work | Work |
| Release binaries | Published for each version tag |
| A model on your own machine, through agentd | Works with a fake model server, not yet tried with a real one |
| agentd downloads agenth by itself | Not built, needs work in agentd |
| A different profile per agentd project | Not built, needs work in agentd |

On 2026-12-22, agentd's own evaluation tasks passed in 8 of 9 runs with
`z-ai/glm-5.3:free` and 3 of 3 with `nvidia/nemotron-3-ultra-550b-a55b:free`.
Small models (Codestral, Ministral) passed none of 3, partly because of rate
limits. That is a smoke test, not a benchmark. What comes next is in the [backlog](backlog/README.md).

## Install

Download a binary for Linux (amd64, arm64) or macOS (arm64) from the
[releases](https://github.com/Israel-Laguan/agenth/releases). For example, on
Linux amd64:

```sh
url=https://github.com/Israel-Laguan/agenth/releases/latest/download
curl -fLO $url/agenth-linux-amd64 -O $url/checksums.txt
sha256sum -c --ignore-missing checksums.txt &&
  install -D agenth-linux-amd64 ~/.local/bin/agenth
```

Or build it from a clone with `go install ./cmd/agenth`. `agenth -version` shows
which one you have.

agenth also needs `bash`, and one package that does not come with it:
**[bubblewrap](https://github.com/containers/bubblewrap)** (`bwrap`), the sandbox for
commands with `-p` and `-f`. Without it these stop with an error. Install it with your
package manager, for example:

```sh
sudo apt install bubblewrap   # Debian, Ubuntu; elsewhere: dnf install, pacman -S
```

Use 0.12.0 or later, or your distribution's security update: older versions have
[CVE-2026-87766](https://github.com/containers/bubblewrap/security/advisories/GHSA-pxhw-h44j-8pfx).
agenth does not check the version.

You do not need bubblewrap over ACP, as under agentd, or with `-no-sandbox`. That
flag gives commands your user's full rights, so use it only where something else
isolates them, such as a container. See [Safety](#safety).

It runs on Linux. It also compiles for macOS, but is not tested there.

## Use it on its own

```sh
export AGENTH_MODEL=your-model
export AGENTH_API_KEY=your-key                    # if the API needs one
export AGENTH_BASE_URL=http://localhost:11434/v1  # default: https://api.openai.com/v1

agenth -p "add a test for the parser"   # one task from a prompt
agenth -f task.md                       # one task from a file
agenth                                  # no task: serve ACP on stdin/stdout
```

The result goes to stdout. Status and errors go to stderr, and a failure exits
with code 1. `agenth -h` lists the options.

stderr also gets a log of the run: the time and tokens of each model call, and each tool
call with the end of its result. Your API key and keys in well-known formats are hidden,
but other secrets a command prints are not, so take care where you store the log.

### Profiles

To switch between models, put them in `~/.agenth/config.json` (`chmod 600` it, as
it holds keys) and pick one with `agenth -profile strong -p "..."`:

```json
{
  "profiles": {
    "local":  { "base_url": "http://localhost:11434/v1", "model": "your-model", "context_tokens": 30000 },
    "strong": { "base_url": "https://api.example.com/v1", "model": "big-model", "api_key": "your-key" }
  }
}
```

A profile with a key needs a `base_url`. `-model` overrides the profile's model. The model settings in the environment
are ignored with `-profile`, so a key never goes to another profile's URL.

### Settings per model

`params` holds more fields for the request, such as output limits and thinking.
They differ between APIs, so agenth sends them as they are. `models` gives one
model its own settings, under its id or under a name you choose:

```json
{
  "profiles": {
    "openrouter": {
      "base_url": "https://openrouter.ai/api/v1",
      "api_key": "your-key",
      "model": "nvidia/nemotron-3-ultra-550b-a55b:free",
      "context_tokens": 200000,
      "params": { "max_tokens": 16000 },
      "models": {
        "quick": {
          "model": "nvidia/nemotron-3-ultra-550b-a55b:free",
          "params": { "max_tokens": 16000, "reasoning": { "enabled": false } }
        }
      }
    }
  }
}
```

`agenth -profile openrouter -model quick` uses the same model without thinking.

- The `params`, `context_tokens` and `run_tokens` of an entry replace the profile's. They are
  never merged, so repeat what you want to keep. `"params": {}` means none.
- A model that is not listed gets the profile's settings.
- `model`, `messages`, `tools`, `stream` and `n` cannot be in `params`.
- Many APIs ignore a misspelled field in `params` without an error. agenth prints
  the params in use when it starts, so check them there.
- Thinking usually counts towards the output limit, so leave room for it.

## Use it from agentd

1. Put `agenth` on the `PATH` agentd runs with, or set the agent's `executable`.
2. Add a profile to `~/.agenth/config.json`, as above.
3. Describe it to agentd in one adapter file per profile. For `strong`:

   ```yaml
   # ~/.agentd/adapters/agenth-strong.yaml
   command: agenth
   args: [-profile, "{{login}}", -model, "{{model}}"]
   egress: ["api.example.com:443"]   # the host in the profile's base_url
   login: { file: .agenth/config.json, under: profiles, entries: [strong] }
   tools: { content_fields: [new] }  # lets agentd's hooks see the text of an edit
   ```

4. Route work to it, and restart agentd:

   ```yaml
   # agentd's config.yaml
   agents:
     coder: { kind: acp, preset: agenth-strong, model: big-model }
   stages:
     exec.turn: { default: coder }
   ```

agentd copies only that profile into each run. The model's commands can still
read that one key, so use a key with a spending limit.

Check a new model with agentd's own tasks, from its repository:

```sh
AGENTD_LIVE_MODEL_AGENTH_STRONG=big-model make eval-agents AGENT=agenth-strong RUNS=1
```

**A model on this machine** needs a different adapter, because `localhost` in
agentd's jail is not your machine. agentd forwards one port, and no profile is
used:

```yaml
# ~/.agentd/adapters/agenth-local.yaml
command: agenth
model: { endpoint: "127.0.0.1:11434" }
env:
  AGENTH_BASE_URL: "{{model_url}}/v1"
  AGENTH_MODEL: "{{model}}"
  AGENTH_CONTEXT_TOKENS: "30000"
tools: { content_fields: [new] }
```

To give a local model `params`, let agentd write a profile instead of using `env`:

```yaml
args: [-profile, local]
files:
  - path: .agenth/config.json
    json:
      profiles:
        local:
          base_url: "{{model_url}}/v1"
          model: "{{model}}"
          context_tokens: 30000
          params: { max_tokens: 4096 }
```

agentd picks an agent by stage and by whether the task changes files, so all its
projects share these routes. The other fields are in agentd's
[adapter guide](https://github.com/Israel-Laguan/agentd/blob/main/docs/acp-adapters.md).

Two things to know about agentd today:

- It refuses the tools of every MCP server but its own, so `-mcp` in `args` does not help.
- Without [this fix](https://github.com/Israel-Laguan/agentd/pull/210) of 2026-12-24, it accepts
  every task the model reports as `completed`, also if agenth says at the end that the last
  command failed or that it stopped the run. With it, such a task goes to a person.

## How it behaves

- **Model:** any API with an OpenAI-compatible `/chat/completions` endpoint and
  tool calling.
- **Tools:** `bash`, `read_file`, `write_file`, `edit_file`, plus those of the MCP servers.
- **MCP:** stdio and streamable HTTP servers, from `-mcp file.json` (the usual
  `{"mcpServers": {...}}` format) or from the ACP parent in `session/new`.
- **ACP:** the parent sends prompts, gets the text, thinking and tool calls as
  updates, and can cancel. A prompt sent while another runs waits for it. The parent is
  asked before every tool except `read_file`. Each prompt reports its token
  usage, if the model API does. If it fails, the usage is in the error's `data.usage`.
- **Limits:** a run stops after 100 turns, when the same calls give the same
  results 3 times in a row, when it keeps going back to earlier calls that give the
  same results, or when every tool call fails for 10 turns in a row. For the last two
  the model is warned after 5. Going back to a call after a file changed is not a
  repeat, and neither is a command with `sleep`, so work and waiting go on.
  An MCP call may take 5 minutes.
- **MCP failures:** a server that does not start ends the session, so that a task never
  runs without its tools. One that ends later is started again. The call it ended in
  is not repeated, as it may have done its work.
- **Token budget:** `run_tokens` in the profile, or `AGENTH_RUN_TOKENS`, stops a run
  before the next request once it has used that many tokens, input included. There
  is no limit by default, and no effect if the API reports no usage.
- **Context:** old tool results are dropped once the history passes about
  `context_tokens` in the profile, or `AGENTH_CONTEXT_TOKENS` (default 100000).
  If that is not enough, the results of the latest turn are cut in the middle. Set it
  below your model's context size. If the API still says the history is too long,
  agenth shortens it and asks again.
- **Cut replies:** if a reply reaches the output token limit, none of its tool
  calls run, as one could hold half a file. The model is told to make smaller calls.
- **Broken replies:** a reply that holds an error, or is not JSON at all, is tried again,
  like a server error. Each retry is shown on stderr, and over ACP as a thought. A reply
  that a content filter stopped ends the run (`refusal` over ACP), and the session
  forgets that prompt. Files it changed stay changed, and the model is told so in the
  next prompt.
- **Thinking:** a model's thinking is sent back with the history, as some APIs
  require. It counts towards the context.
- **Failed commands:** if the last command failed when the model says it is done,
  it is sent back once to fix that or explain it. If the last command still
  failed after that, the reply is printed but the exit code is 1. Over ACP, a last
  message says so. A command that ends in a pipe to `head`, `tail`, `tee` or `cat`
  counts as failed if an earlier part of that pipe did.
- **Background commands:** over ACP and with `-no-sandbox`, what a command leaves running
  is stopped when the session ends, even if it used `setsid` or agenth was killed with
  `kill -9`. Only a process that also cleared its environment is missed, and on macOS
  one that left its process group. In the sandbox it ends with the command.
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
- It cannot read `~/.agenth/config.json`, where your API keys are. If that file is
  inside the working directory, agenth stops.

The sandbox does not cover:

- ACP sessions, where the parent approves each call. agentd also runs agenth in
  its own jail.
- MCP servers.
- `read_file` in ACP sessions and with `-no-sandbox`: it can read your profiles
  if they are inside the working directory.
- Secrets in files `bash` can read, such as `~/.aws`: what it prints goes to the
  model. Without the sandbox, a command can also find hidden variables.
- Files changed in the working directory, such as build scripts or `.git/hooks`,
  when you run them yourself later.
- Local services that listen on a socket file outside `/run` and `/tmp`.

## Releasing

Push a version tag. The release workflow runs the tests, then publishes the
binaries with their checksums. A tag such as `v0.2.0-rc1` becomes a pre-release.

```sh
git tag v0.1.0 && git push origin v0.1.0
```

## History

This repository began as a snapshot of the harness from
[agentd](https://github.com/Israel-Laguan/agentd), which could not build
without it. That code and its docs are in the git history (`dd8b152`).
