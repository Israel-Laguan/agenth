# Backlog

The goal is a version agentd can use for real work. agenth stays small: what
belongs to the coordinator (memory, approvals, retries across tasks, choosing an
agent) is agentd's.

## In agentd

agenth is usable without these. They make it convenient. A2 to A5 are described in the
[findings](stress-test-findings.md#under-agentd).

| Item | Why |
| --- | --- |
| Show agenth's stop reason to the person, and in the timeline (A2). | They read only "the agent reported no outcome", after 3 paid attempts. |
| Allow the tools of other MCP servers (A3). | All are refused, so `-mcp` is of no use there. |
| Do not read "429" in an MCP server's stderr as a quota problem (A4). | The task waits for a quota that is not the problem. |
| Record the tokens of a cancelled attempt, or one past its deadline (A5). | They are missing from the task's cost. |
| Read the tokens of a failed prompt from `data.usage` in the ACP error. | agenth reports them there, but agentd still records 0. |
| Download a pinned agenth version and check its checksum. | Today you install it yourself. |
| Choose the agent by project. | Routes know the stage and whether files change, not the project. |
| Wait out rate limits and outages. | A long rate limit, or half a minute of provider errors, ends the task. Free models hit this often. |
| Log how each attempt ended. | The daemon's log does not say that a task failed. |
| Fix the links to agenth's old `docs/`, and the README's "unmaintained harness". | Those files are only in agenth's history now. |

## Next in agenth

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
