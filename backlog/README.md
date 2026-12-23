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
- [x] Run under a real agentd daemon after the stress test: [findings](stress-test-findings.md#under-agentd).
- [ ] Push the tag `v0.1.0`, and check that agentd runs the published binary.

## In agentd

agenth is usable without these. They make it convenient.

| Item | Why |
| --- | --- |
| Merge the branch `fix/acp-unverified-reports` (A1 and A6 in the [findings](stress-test-findings.md#under-agentd)). | Until then, unverified work counts as done, and a right answer can be lost over the shape of its report. |
| Show agenth's stop reason to the person, and in the timeline (A2). | They read only "the agent reported no outcome", after 3 paid attempts. |
| Allow the tools of other MCP servers (A3). | All are refused, so `-mcp` is of no use there. |
| Do not read "429" in an MCP server's stderr as a quota problem (A4). | The task waits for a quota that is not the problem. |
| Download a pinned agenth version and check its checksum. | Today you install it yourself. |
| Choose the agent by project. | Routes know the stage and whether files change, not the project. |
| Count attempts that hit the task deadline (agentd B-126, fix in Israel-Laguan/agentd#209). | A model that hangs is retried forever. |
| Wait out rate limits and outages (agentd B-127, B-128). | A long rate limit, or half a minute of provider errors, ends the task. Free models hit this often. |
| Accept `report_outcome` without `result`, or make the tool's schema require it (agentd B-129, fix in Israel-Laguan/agentd#209). | Models leave it out, as it is marked optional, and the report is refused. One correct run most likely failed on this. |
| Log how each attempt ended (agentd T-090). | The daemon's log does not say that a task failed. |
| Fix the links to agenth's old `docs/`, and the README's "unmaintained harness". | Those files are only in agenth's history now. |

## Next in agenth

| Item | Priority |
| --- | --- |
| Run log, on stderr: each model call (time, tokens) and each tool with its result. With `-p` a bad run cannot be diagnosed. Retries are shown already. Known key formats should be redacted. | P1 |
| Send a tool's output as ACP `rawOutput` too. agentd's timeline shows only that field, so it says `failed` without the reason. | P2 |
| Report the tokens a run used before it failed. An ACP error carries no usage, so agentd records 0. | P2 |
| Give up on a silent model sooner. A request may take 10 minutes, which is also agentd's default task deadline, so the run is killed before agenth can retry or say why. | P2 |
| Memory and process limits for commands. agentd's old worker used one `ulimit` line. | P2 |
| Time budget per run. Tokens have one (`run_tokens`), off by default. | P2 |
| At the turn limit, one last turn without tools, so the work done is summarized. | P2 |
| Try a real local model through agentd. Only a fake model server was used so far. | P2 |
| Network allowlist for the sandbox: reach only named hosts, instead of all with `-net`. agentd's `internal/sandbox/egress` can be adapted. | P3 |
| Summarize old turns (decisions, files changed, work left, errors), and shrink large old tool arguments. Only old tool results are dropped today. | P3 |
| Load MCP tool schemas on demand (agentd T-064). Every schema goes out with every request, which matters with many tools. | P3 |
| Warn about unknown `AGENTH_` variables. A misspelled `AGENTH_CONTEXT_TOKENS` is ignored in silence, while a misspelled profile field is an error. | P3 |
| Show only the message of a model API error. The whole body is passed on, and OpenRouter's holds the account's user id, which ends up in agentd's task comments. | P3 |
| An `optional` mark for servers in `-mcp` files. Today one that does not start refuses the session. | P3 |
| The repeat check does not see a loop that waits (`sleep`) or rewrites a file each time. Only the turn limit and `run_tokens` stop it. | P3 |
| Sandbox on macOS, and optionally for ACP sessions. | P3 |

## Not planned

- Subagents (B-057), until a real task needs them.
- Plugins (B-063): MCP servers replace them.
- Provider routing (B-061), memory and approvals: agentd does these.

The numbers are from agentd's old harness backlog, in git at `dd8b152`.
