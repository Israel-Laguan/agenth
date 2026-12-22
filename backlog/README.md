# Backlog

Chosen by comparing agentd's old harness backlog and its builtin worker with
what agenth does today.

| Item | Priority |
| --- | --- |
| Catch "done" with nothing done. agentd's loop did this in 2 of 3 runs of an ambiguous task. Only a failed last command is caught today. | P2 |
| Network allowlist for the sandbox: reach only named hosts, instead of all with `-net`. agentd's `internal/sandbox/egress` can be adapted. | P3 |
| Memory and process limits for commands. | P3 |
| Stop when one tool keeps failing with different arguments. Only identical calls with identical results are caught today. | P3 |
| Summarize old turns (decisions, files changed, work left, errors), and shrink large old tool arguments. Only old tool results are dropped today. | P3 |
| Load MCP tool schemas on demand (agentd T-064). Every schema goes out with every request, which matters with many tools. | P3 |
| Sandbox on macOS, and optionally for ACP sessions. | P3 |

Dropped from the old backlog: B-057 (agenth has no subagents), B-061 (nothing to
route between), and B-063 (MCP servers replace plugins). B-089 is done:
`edit_file`, and `write_file` refuses files too large to have been read whole.
The original tickets are in git at `dd8b152`.
