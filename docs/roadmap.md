# Roadmap

agenth stays small. What belongs to the coordinator (memory, approvals, retries across tasks, choosing an agent)
is agentd's. P2 comes before P3.

## Next

| Item | Priority |
| --- | --- |
| Send a tool's output as ACP `rawOutput` too. agentd's timeline shows only that field, so it says `failed` without the reason. | P2 |
| Give up on a silent model sooner. A request may take 10 minutes, which is also agentd's default task deadline, so the run is killed before agenth can retry or say why. | P2 |
| Memory and process limits for commands. agentd's old worker used one `ulimit` line. | P2 |
| Time budget per run. Tokens have one (`run_tokens`), off by default. | P2 |
| At the turn limit, one last turn without tools, so the work done is summarized. | P2 |
| Try a real local model through agentd. Only a fake model server was used so far. | P2 |
| Network allowlist for the sandbox: reach only named hosts, instead of all with `-net`. agentd's `internal/sandbox/egress` can be adapted. | P3 |
| Summarize old turns (decisions, files changed, work left, errors), and shrink large old tool arguments. Only old tool results are dropped today. | P3 |
| Load MCP tool schemas on demand. Every schema goes out with every request, which matters with many tools. | P3 |
| An `optional` mark for servers in `-mcp` files. Today one that does not start refuses the session. | P3 |
| The repeat check does not see a loop that waits (`sleep`) or rewrites a file each time. Only the turn limit and `run_tokens` stop it. | P3 |
| Sandbox on macOS, and optionally for ACP sessions. | P3 |

## Not planned

- Subagents, until a real task needs them.
- Plugins: MCP servers replace them.
- Provider routing, memory and approvals: agentd does these.
