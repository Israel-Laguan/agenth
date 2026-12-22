# Backlog

The goal is a version agentd can use for real work. agenth stays small: what
belongs to the coordinator (memory, approvals, retries across tasks, choosing an
agent) is agentd's.

## 0.1.0: agentd can run it

- [x] A run cannot hang, loop on failures, or claim success after an empty
  answer or a failed command. Rate limits are waited out.
- [x] Profiles, so each adapter gets its own model and key.
- [x] ACP: agentd's tools are recognized, token usage is reported, and the model
  is not told that nobody can answer.
- [x] Checked with real models in agentd's jail.
- [x] Release workflow.
- [ ] Push the tag `v0.1.0`, and check that agentd runs the published binary.

## In agentd

agenth is usable without these. They make it convenient.

| Item | Why |
| --- | --- |
| Download a pinned agenth version and check its checksum. | Today you install it yourself. |
| Choose the agent by project. | Routes know the stage and whether files change, not the project. |
| Accept `report_outcome` without `result`, or make the tool's schema require it. | Models leave it out, as it is marked optional, and the report is refused. One correct run most likely failed on this. |
| Fix the links to agenth's old `docs/`, and the README's "unmaintained harness". | Those files are only in agenth's history now. |

## Next in agenth

| Item | Priority |
| --- | --- |
| Run log: which tools ran, with what result. With `-p` a bad run cannot be diagnosed. Known key formats should be redacted. | P2 |
| Memory and process limits for commands. agentd's old worker used one `ulimit` line. | P2 |
| Token and time budget per run. Tokens are counted, but never stop a run. | P2 |
| At the turn limit, one last turn without tools, so the work done is summarized. | P2 |
| Try a real local model through agentd. Only a fake model server was used so far. | P2 |
| Notice loops of calls that succeed. Only identical turns and failures are caught, so two alternating calls run to the turn limit. | P3 |
| Network allowlist for the sandbox: reach only named hosts, instead of all with `-net`. agentd's `internal/sandbox/egress` can be adapted. | P3 |
| Summarize old turns (decisions, files changed, work left, errors), and shrink large old tool arguments. Only old tool results are dropped today. | P3 |
| Load MCP tool schemas on demand (agentd T-064). Every schema goes out with every request, which matters with many tools. | P3 |
| Sandbox on macOS, and optionally for ACP sessions. | P3 |

## Not planned

- Subagents (B-057), until a real task needs them.
- Plugins (B-063): MCP servers replace them.
- Provider routing (B-061), memory and approvals: agentd does these.

The numbers are from agentd's old harness backlog, in git at `dd8b152`.
