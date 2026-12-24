# Development

## Layout

| Folder | What it does |
| --- | --- |
| `cmd/agenth` | The program: flags, the environment, profiles, the version, the run log. The rest gets these as values |
| `internal/acpserver` | Lets a parent process drive the agent over ACP |
| `internal/agent` | The loop: asks the model, runs its calls, notices when it is stuck, shortens the history |
| `internal/tools` | What a model can call: `bash`, files and MCP servers. Also the sandbox, and ending what was left running |
| `internal/llm` | Requests to the model API, retries, and the many shapes of its replies |
| `internal/llmtest` | A fake model API for tests |

Imports go one way:

```mermaid
flowchart LR
  cmd["cmd/agenth"] --> acpserver --> agent --> tools
  agent --> llm
```

`cmd/agenth` also imports the others directly, and `acpserver` uses types from `llm` and `tools`.
`tools` and `llm` import none of the others.

The folder is `cmd/agenth`, not just `cmd`, because `go install` names the program after it.

## Build and test

You need the Go version in `go.mod`, `bash`, and for the sandbox tests
[bubblewrap](../README.md#install). Without a working `bwrap` those tests are skipped, so look for that
with `-v`. CI fails instead.

```sh
go build ./...
go vet ./...
go test -race ./...
GOOS=darwin go vet ./...   # it must still compile for macOS
```

The tests in `cmd/agenth` run the real program against a fake model API, so they show whether a change
is visible to users. The others test one package from the inside. No test needs a key or the network.

## Decisions

- **Settings replace, never merge.** `params` of a model replaces the profile's. Merging can build a
  request the API refuses, though no single place in the file is wrong.
- **No translation between providers.** `params` is sent as it is. Turning off thinking alone has several
  spellings, and an API ignores the wrong one in silence. See
  [Provider quirks](configuration.md#provider-quirks).
- **Unknown fields in a profile are errors.** A misspelled `base_url` would send your key to the default API.
- **Thinking goes back as it came,** because some APIs refuse a tool's result without it.
- **A call is never repeated by agenth,** if an MCP server ends in the middle of it. It may have done its work.
- **MCP instead of plugins.** What belongs to the coordinator is agentd's. See the [roadmap](roadmap.md).

A comment that starts with `shortcut:` marks a known limit, and says when to replace it.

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
