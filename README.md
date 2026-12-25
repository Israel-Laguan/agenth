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
limits. That is a smoke test, not a benchmark. What comes next is in the [roadmap](docs/roadmap.md).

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

Or build it with Go, from a clone with `go install .`, or, from the first
release after v0.1.0 on, without one:

```sh
go install github.com/Israel-Laguan/agenth@latest
```

`agenth -version` shows which one you have.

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
isolates them, such as a container. See [Safety](docs/safety.md).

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

To switch between models, put them in [profiles](docs/configuration.md#profiles).

## Safety

With `-p` and `-f` nobody approves commands, so they run in a sandbox: they can write only to
the working directory and a private `/tmp`, and have no network unless you pass `-net`. They can still
**read** most of your disk, and what they print goes to the model. ACP sessions and MCP servers are not
sandboxed. Read [Safety](docs/safety.md) before you use it on anything that matters.

## Documentation

- [Configuration](docs/configuration.md): environment variables, profiles, settings per model, provider quirks
- [Use it from agentd](docs/agentd.md): adapters, routes, local models
- [How it behaves](docs/behavior.md): tools, MCP, ACP, limits, failures
- [Safety](docs/safety.md): what the sandbox covers, and what it does not
- [FAQ](docs/faq.md)
- [Benchmark](docs/benchmark.md): compare it with opencode, cline, agy, codex and claude
- [Development](docs/development.md): code layout, tests, releasing
- [Roadmap](docs/roadmap.md)
