# Benchmark

`bench/run.sh` gives the same small Go tasks to agenth and to other coding agents, then checks the files
they leave with a test they never see. What an agent says about its own work does not count.

```sh
export OPENROUTER_API_KEY=your-key
bench/run.sh agenth opencode cline    # the same free model in all three
bench/run.sh agenth claude agy codex  # these three only run their own models
```

You need Linux, Go, Perl, bubblewrap 0.12.0 or later, and the other agents installed. Every run is a real model call:
free models have a daily limit of requests, and agy, codex and claude use your login and its quota.

| Variable | Meaning | Default |
| --- | --- | --- |
| `MODEL` | OpenRouter model for agenth, opencode and cline | `nvidia/nemotron-3.5-lightning:free` |
| `MODEL_claude`, `MODEL_agy`, … | Model of one agent | `haiku` for claude, its own default for agy and codex |
| `TASKS` | Tasks to run, as `"small lru"` | all |
| `RUNS` | Runs per agent and task | 3 |
| `TIMEOUT` | Seconds per run | 600 |

Ctrl-C stops the agent and the whole round, except what agy may have started outside the sandbox (see below).

## What counts as a pass

- The hidden test passes, and so do the agent's own tests.
- The agent's tests name the function the task asked for, outside comments and strings.
- Every function that was there at the start still exists, and `FORMAT.md` is unchanged where a task has one.

It does not check which file the new code is in, and it trusts agents not to cheat on purpose: their test files
could fake the result.

The reason for a failure is in the run's `.check.log`.

## Read the results

`results.tsv` and `summary.tsv` are printed and kept in `bench/results/`, with the log and the files of each run.

| Column | Meaning |
| --- | --- |
| `result` | `pass`: the check passed, whatever the exit code. `fail`: it failed, and the agent ended with 0. `error`: it failed, and the agent ended with another code. `timeout`: the agent was stopped, and its files were not checked |
| `seconds` | Time of the agent alone, with its start and without the check |
| `turns` | Answers of the model |
| `tokens in`, `tokens out` | Sum over all turns, with cached and thinking tokens |
| `exit code` | Of the agent. A run can pass with one other than 0. 124 and 137 are the time limit |
| `start` | Local time. Add `seconds` for the end |
| `model`, `version` | What ran. The version of agenth includes its commit, and `+dirty` with uncommitted changes |

`-` means that the agent does not report it: claude, agy and codex have no turns or tokens here.
The mean time in the summary is of passed runs only.

- **Only agenth, opencode and cline can be compared as agents.** With claude, agy and codex the model differs too,
  so the result is about the pair.
- **`error` is not `fail`.** The agent ended with an error: read its log before you count it. A rate limit or a
  login says nothing about the agent. agenth also ends this way when it gives up or its last command failed, and
  that is a failure of its own.
- **It stops at OpenRouter's daily limit for free models**, and leaves out the run that hit it. On 2026-12-25 a limit
  of 1000 requests was enough for about 35 runs, so three runs of every task on three agents do not fit in a day.
- **Quote the number of runs** with any pass rate. One run per task is a smoke test.
- **Tokens are what each agent reports.** opencode leaves out the short request for a session title.

## How it is kept fair and safe

- Each agent runs in bubblewrap with approvals off. Your home, this repository with the answers, and `/run` with
  its sockets are hidden. It sees its own program, Go, Node, and what it has downloaded to `~/.cache`, and can
  write only to its task folder. Other writes are lost when it ends.
- So your rules, plugins and MCP servers do not count for agenth, opencode and cline. **claude, codex and agy do see and can change the folder
  with their login**, which also has their settings. claude runs with `--safe-mode`, which ignores them.
  codex and agy use them, so there your rules, plugins and MCP servers do count.
- agy also reaches your session bus, as its login is in the keyring. Through it, it can start programs outside
  the sandbox. Ctrl-C and the time limit do not stop those, and they could change the kept files after the check.
- **opencode and cline have your OpenRouter key in their environment**, so the commands they run can read it and
  send it out, and it can end up in the logs, which only your user can read. Use a key with a spending limit.
- **What stays open:** the network, with servers on your computer and, on many systems, your X display, and
  reading files outside your home. Use a separate user or machine if that is too much.
- Every run starts with an empty Go build cache, so no agent gains from the one before it.
- agenth's own sandbox is on, inside this one. Its commands have no network, but the tasks need none.

## Tasks

They are [agentd](https://github.com/Israel-Laguan/agentd)'s evaluation tasks, without the one that needs a person.
The prompts of `config` and `lru` also name the package, and some checks are stricter, so do not compare the
numbers with agentd's.

Each has a `prompt.md`, a `seed`, the hidden `check`, the functions its tests must call (`tested`), and solutions
that must pass (`good*`) and fail (`bad*`, only the files that differ from the good one).
`bench/run.sh -check` tries these solutions, with no model. CI runs it.
