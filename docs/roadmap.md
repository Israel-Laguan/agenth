# Roadmap

agenth stays small. What belongs to the coordinator (memory, approvals, retries across tasks, choosing an agent)
is agentd's. P2 comes before P3.

## Next

| Item | Priority |
| --- | --- |
| Send a tool's output as ACP `rawOutput` too. agentd's timeline shows only that field, so it says `failed` without the reason. | P2 |
| Report a silent model as an outage when `run_seconds` ends the run. With the 540 seconds that [agentd.md](agentd.md) recommends, the budget ends before agenth gives up on the model (4 tries, each of 10 minutes for a local one and 4 minutes for a hosted one). The run then says only that it used up its time budget, so agentd spends a retry instead of waiting. If the model was silent when the budget ended, fail with the `sent nothing for` error, which agentd reads as an outage. A run that was working keeps today's result. | P2 |
| Try a real local model through agentd. Only a fake model server was used so far. | P2 |
| Network allowlist for the sandbox: reach only named hosts, instead of all with `-net`. agentd's `internal/sandbox/egress` can be adapted. | P3 |
| Summarize old turns (decisions, files changed, work left, errors), and shrink large old tool arguments. Only old tool results are dropped today. | P3 |
| Load MCP tool schemas on demand. Every schema goes out with every request, which matters with many tools. | P3 |
| An `optional` mark for servers in `-mcp` files. Today one that does not start refuses the session. | P3 |
| The repeat check does not see a loop that waits (`sleep`) or rewrites a file each time. Only the turn limit, `run_tokens` and `run_seconds` stop it. | P3 |
| Sandbox on macOS, and optionally for ACP sessions. | P3 |

## Not planned

- Subagents, until a real task needs them.
- Plugins: MCP servers replace them.
- Provider routing, memory and approvals: agentd does these.
