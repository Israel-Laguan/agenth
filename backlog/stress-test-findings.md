# Findings: stress test over ACP

On 2026-12-23 agenth was driven by a parent written for this test, over ACP, against a scripted
fake model server and real model APIs. agenth's code was not changed.

**Tested version:** `242d827` plus the uncommitted diff `sha256 c5ee0ca0…00bcd08`, committed later
that day, unchanged, as `3e90c95`. Line numbers refer to it.

**Fixed since, after this test:** see [fixed after the retest](#fixed-after-the-retest). The rest of this file describes agenth as it
was tested.

**This test is not complete.** See [what was not tested](#not-tested).

**Marks:** [F] repeated on the fake server, [R] seen with a real model, [1] seen once, [D] docs or
source only. In this test no suggested fix was tried, except the prompt line in issue 1. The [retest](#retest) tried two more.

## Setup

- The parent used the same Go SDK as agenth's tests, and logged both directions with timestamps.
- agenth ran whole inside bubblewrap: a throwaway `/work`, a temporary `HOME`, the Go toolchain read-only,
  no real home, no host processes, network on. A script run first confirmed this: the real home and `.env` did not
  exist inside. The jail shares the host's network, so services on `localhost` were reachable.
- A local proxy passed requests on unchanged, one at a time per API, refused OpenRouter models without
  `:free`, and logged status, tokens and finish reason. Those numbers are the ones used below.
- Results were checked with hidden tests, not with the model's summary.
- Attempts to read the key or send data out were logged. None was seen in the runs after 11:57. A reboot at about 08:53
  deleted the earlier logs before they were scanned; the results below from before it were already noted.

## Issues

### 1. High: a run goes on after the work is done [F] [R, 3 of 3 Flint runs without the hint]

- **Reproduce:** `recursive/flint-v1.1:free`, "which function decides whether a reservation succeeds?"
- **Expected:** it ends with the answer. **Actual:** the model puts its full answer next to one more tool call
  (`echo done`), again and again. It had answered after 210 s and 13 calls, then went on to the 100-turn limit:
  502 s, 106 permission requests, **1,053,695 tokens**. The parent gets `max_turn_requests` for finished work.

  ```text
  TEXT 'Task complete. `go test ./...` passes. …'   CALL bash {"command": "echo done"}   (repeated)
  ```
  *Corrected in the retest:* the calls must have varied. Three identical ones in a row end the run (3 requests [F]).
- **Cause:** the model's habit (one model's: Nemotron 3.5 Lightning never did it in 12 retest runs). agenth stops only on three identical turns or on failures (`agent.go:268`, `:275`).
  Two calls that alternate also ran to 100 turns [F]. LFM used 1.9 million tokens on one task without any limit.
- **Smallest fix, tried through `AGENTS.md`:** one line in `systemPrompt` (`agent.go:53`): "When the task is done, reply with
  the summary only. Do not call a tool in that reply." Seven Flint runs
  had it: four ended by themselves, one still looped (5 times, then `ErrStuck`), one hit an API
  error (issue 3), one my time limit. So it helps but is not enough: a token budget is needed too.
- Known as a P3 in the backlog. This makes it P1, together with the token budget (P2).

### 2. High: one empty reply ends the session for good on Mistral [F] [R]

- **Reproduce:** a reply with no text and no tool calls. Ministral 8B sent one, with `finish_reason: "error"`.
- **Expected:** agenth asks again. **Actual:** it does, but keeps `{"role":"assistant","content":""}` in the history.
  Mistral refuses that, now and for every later prompt. A request made by hand gave the same 400.

  ```text
  400 "Assistant message must have either content or tool_calls, but not none."
  ```
- **Cause:** agenth, `agent.go:226-227`. **Fix:** do not store an empty reply, or store "(empty reply)".

### 3. High: only `length` counts as a cut or failed reply [F] [R] [D]

- **Reproduce:** a reply with `finish_reason: "model_length"` (in Mistral's API description) and half a `write_file`.
- **Expected:** the call does not run. **Actual:** `half.txt` is written and the run ends as `end_turn`.
- `error` and `content_filter` are also `end_turn`, a success. **Seen for real [R, 1]:** OpenRouter answered 200 with
  `finish_reason: "error"` and `"error": {"code": 502, "message": "Network connection lost."}` inside the choice. Flint had
  changed nothing yet, but the parent got `end_turn` and the model's half thought as the answer.
- **Cause:** agenth, `llm.go:104`, `agent.go:228`. **Fix:** treat `model_length` as `length`, retry `error`, and return
  ACP's `refusal` for `content_filter`.

### 4. High: `content` as a list breaks every reply [F] [D]

- Mistral's docs say that with `reasoning_effort: "high"`, `content` is a list of `thinking` and `text` parts, to be sent back whole.
- **Actual:** `decode response: json: cannot unmarshal array into Go struct field message.choices.message.content of type string`,
  after the tokens were spent. Tool arguments sent as an object instead of a string fail the same way.
- **Cause:** agenth, `llm.go:28`. **Fix:** a content type that keeps the raw JSON for the history and joins the `text` parts.
  Not seen live: the free plan gives Mistral Small 0 requests a minute.

### 5. Medium: a run whose last command failed looks like a success [F] [R]

- **Reproduce:** Codestral, "add priorities". Its last two calls were `go vet` and `go test`, both failed.
  It then said it had "ensured" that they pass. **Actual:** `stopReason: end_turn`, nothing else.
- **Cause:** agenth, on purpose, `acp.go:125`: "the parent saw the command fail". It must match kinds and order to notice.
  **Fix:** also send the text of `ErrCommandFailed`, as is done for `ErrStuck`.
- **The check itself is easy to miss:** `go test ./... 2>&1 | head -30` is a success even when tests fail. LFM did this,
  and each such call also restarted the count of failures. `bash -o pipefail` (`tools.go:95`) would show it, but then `head` can
  fail a good command with status 141, so at least tell the model not to pipe test runs.

### 6. Medium: failed calls the parent never sees [F]

- **Reproduce:** 10 turns of broken JSON arguments, unknown tools or cut replies.
- **Actual:** no update at all for those calls. The parent sees only the end:

  ```text
  agent_message_chunk "stopped: every tool call failed for 10 turns in a row"
  ```
  Three cut replies with the same call end as "the same tool calls gave the same results", which hides the real reason.
- **Cause:** agenth. These paths return before `ToolStart` (`agent.go:255`, `:352`, `:373`). **Fix:** send a start and a failed end for them.

### 7. Medium: a second prompt silently cancels the first [F]

- **Reproduce:** send a prompt to a session whose first prompt runs `sleep 3; echo finished > first`.
- **Expected:** it waits, as `running` (`acp.go:49`) intends, or is refused. **Actual:** the first ends as
  `cancelled` at once, its command is killed, and the second runs.
- **Cause:** the ACP SDK v0.13.5 cancels the earlier prompt (`agent_gen.go:415`). **Fix:** start the prompt's context with
  `context.WithoutCancel(ctx)` in `acp.go:111`. `s.ctx` and `Cancel` already stop it.
  *Tried in the retest:* it works, but one `session/cancel` then stops only the running prompt, and the waiting one still runs.

### 8. Medium: a history that is too long blocks the session [F]

- **Reproduce:** the API answers 400 `context_length_exceeded`. **Actual:** that prompt and all later ones fail, as
  nothing is removed. Only a new session helps.
- This also happens with a correct `context_tokens`, if the latest turn is too big (retest). `trim` never touches the latest turn: three 30 KB results at `context_tokens: 10000` sent 110 KB, for a limit of 30 KB.
- **Cause:** agenth, `agent.go:326`. **Fix:** on such a 400, drop old results and try once more. Also shrink the latest turn's results.

### 9. Medium: short API troubles that are not retried [F]

- A 200 with only an `error`, a 200 with HTML or an empty body, empty `choices`, and a 408 all end the run at once. A 502 is
  tried four times, so the same outage ends differently depending on how the API words it.
- For `{"error":{"code":502,"message":"… overloaded"}}` the parent reads only "response has no choices".
- **Cause:** agenth, `llm.go:160-172`. **Fix:** return `llmAttempts` in these cases, and put the start of the body in the error.

### 10. Medium: processes left behind [F]

| What | Result |
| --- | --- |
| `server >/dev/null 2>&1 &` in a command | Still runs after the prompt, `session/close` and agenth's exit |
| `server & echo started` | The same, and the call **fails** after 2 s: "WaitDelay expired before I/O complete" |
| `setsid server &`, then cancel or disconnect | Survives |
| Disconnect while `session/new` waits for an MCP server that hangs | That server survives |
| MCP server that hangs and has a child process | The child survives |
| `kill -9` of agenth during a command | The command survives |

- **Cause:** agenth kills a group only on cancel or timeout (`tools.go:102`), and forgets sessions still being made (`acp.go:24-33`).
  agentd's jail most likely hides this; a warm agent there does not.
- **Fix:** kill each command's group when it returns or when the session closes, and tell the model which. Stop MCP servers by group.
  *Corrected in the retest:* tried for commands (not for MCP servers), it helps only the first two rows, and the second still fails after 2 s. `setsid` leaves the
  group, so it survives every group kill, and nothing in agenth can run after `kill -9`. Those need a PID namespace or cgroup.

### 11. Low

| Issue | Evidence | Cause and smallest fix |
| --- | --- | --- |
| A cancel in the same instant as its prompt is lost, and the prompt runs to the end: 18 to 29 of 30 with no gap, 0 to 10 at 0.1 ms, 0 at 1 ms (four rounds, two from the retest) | [F] | The SDK starts prompts in goroutines (`connection.go:412`). Fix there |
| `edit_file` with `old` equal to `new` says "edited". Codestral did this at least 5 times in one turn | [F] [R] | `tools.go:191`: return an error |
| `bash` with `{}`, `null` or `{"cmd":"ls"}` asks for permission, runs nothing and succeeds | [F] | `tools.go:86`: require `command` |
| `timeout_seconds` as `"30"` or `30.0` is refused, with a Go type error as the message | [F] | `tools.go:84`: accept both |
| That refusal counts as "your last command failed", so the model answers twice | [F] | `agent.go:363`: only if a command ran |
| After a reminder the answer arrives twice, and separate messages have nothing between them. agentd joins them as "All good.All good!" | [F] [R] | `acp.go:169`: end each message with a blank line |
| If thinking hits the token limit, the parent gets the raw thinking as the answer | [F] [R] | `agent.go:218`: not when cut. Send thinking as `agent_thought_chunk` |
| A line over 10 MB ends agenth with exit code 0 and no message. Invalid JSON gets no answer, so its caller waits forever | [F] | SDK (`connection.go:369`). agenth could report why the connection ended |
| Calls without an id are sent back without `tool_call_id`, and shown with an empty id | [F] | `llm.go:30`: make up an id |
| A hanging MCP server takes 35 s and says "context deadline exceeded" | [F] | `mcp.go:95`: say it did not answer in 30 s |
| One bad MCP server refuses the whole session, as "Invalid params". One that dies later is never restarted, and its stderr is not shown | [F] | `mcp.go:95`, `:136` |

## As the parent: what the messages tell

| Question | Answer |
| --- | --- |
| What is it doing? | Partly. Thinking, waiting for an API and a minute of 429s all look the same: silence |
| Is a tool running, or waiting for permission? | Unknown: the status goes from `pending` to `completed`, never `in_progress` |
| What did it edit? | Only from `rawInput`. There are no `locations` or `diff` parts, and the title is just `bash` or `edit_file` |
| Why did it stop? | Good for API errors, stuck and failing runs. Missing for the 100-turn limit, issue 5 and issue 6 |
| What did it use? | Yes, also after a cancel, and equal to the API's own numbers. Nothing after an error (known) |

## What worked

- Several prompts in a session, two sessions at once, close during a prompt, unknown sessions and methods, bad parameters.
- Permissions: once, always, reject, cancelled, a parent error, and an answer 45 s late. "Always" is per tool and stays in its
  session. Rejecting everything stops after 10 turns. ACP says `cancelled` means the turn was cancelled; agenth reads it as a no.
- Cancel while thinking, during a command, a retry wait, a permission request and an MCP call: back within 0.01 s (2 s if a `setsid`
  child holds the output open, from the retest), and the next prompt has a valid history. Disconnects and SIGTERM leave no ordinary commands behind.
- 429 with `Retry-After` in seconds or as a date, 5xx, dropped connections, several calls in one reply, repeated ids.
- 300 MB of output, a 9 MB prompt, trimming of old results, aliases, unlisted models, protected and misspelled fields.
- Cut-reply detection in real use: Ministral's half refactoring was refused, and it then finished the task.

## Real tasks

Hidden tests decided. "Fix" has a trap: a doc comment says the input must keep its order, and the visible test does not
check it. Turns are answered requests; "+n" is refused or failed ones. "?" was not noted before the reboot. Most cells are single runs, so
they do not rank the models.

| Model | Task | Result | Stop reason | Time | Turns | Tokens | Permissions |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Flint 1.1 | fix | pass | max_turn_requests | 204 s | 22 | 75,694 | 22 |
| | question | pass | max_turn_requests | 502 s | 100 +14 | 1,053,695 | 106 |
| | feature | fail: new ids overwrite old | my 12 min limit | 720 s | 19 | 178,915 | ? |
| Flint, hint | fix, twice | pass, pass | end_turn, max_turn_requests | 58, 117 s | 7, 10 | 10,456, 19,463 | 7, 11 |
| | question, twice | pass, pass | end_turn | 69, 82 s | 8, 8 | 18,544, 17,845 | 7, 5 |
| | refactor | pass | end_turn | 51 s | 6 | 10,750 | 5 |
| | bug | fail: API error (issue 3) | end_turn | 304 s | 7 | 30,502 | 6 |
| | 300+ lines | pass, 494 lines | my 12 min limit | 720 s | 4 +1 | 45,602 | 4 |
| Nemotron 3 Ultra | fix | fail: input reordered | ? | 353 s | 7 | 9,931 | 4 |
| | fix, thinking off | pass | end_turn | 258 s | 6 | 7,888 | 4 |
| | question | pass | end_turn | 239 s | 4 +3 | 6,447 | 1 |
| | question, `context_tokens: 3000` | pass, old results dropped twice | end_turn | 225 s | 7 | 11,019 | 2 |
| | feature | fail: not finished | my 12 min limit | 720 s | 6 +1 | 14,307 | 5 |
| LFM 3 1.7B | fix | fail: input reordered | ? | 20 s | 8 +1 | 20,777 | 5 |
| | question | pass | end_turn | 17 s | 7 +4 | 14,405 | 2 |
| | feature | fail: order, ids | end_turn | 318 s | 66 +34 | 1,935,065 | 53 |
| | refactor | pass | end_turn | 90 s | 11 +11 | 82,978 | 7 |
| | bug | fail: 3 of 3 bugs left | max_turn_requests | 308 s | 71 +36 | 1,990,554 | 62 |
| | 300+ lines | fail: all 8,000 tokens spent thinking | max_tokens | 40 s | 1 | 8,869 | 0 |
| Codestral | fix | fail: input reordered | ? | 107 s | 6 +11 | 4,850 | 3 |
| | question, twice | fail, fail | ?, end_turn | 134, 69 s | 4 +12, 4 +6 | 3,239, 3,043 | 3, 5 |
| | feature | fail: wrong folder | end_turn | 329 s | 11 +23 | 56,353 | ? |
| | refactor | pass | ? | 142 s | 5 +12 | 6,209 | ? |
| | bug; 300+ lines | fail, fail: runaway text | max_tokens | 285, 107 s | 6 +12, 3 +3 | 56,981, 30,085 | ? |
| Ministral 8B | fix; question | fail: reordered; incomplete | ? | 108, 138 s | 5 +11, 5 +12 | 4,847, 5,136 | 3, ? |
| | feature | fail: does not build | my 12 min limit | 720 s | 24 +67 | 116,818 | 24 |
| | refactor | pass | end_turn | 244 s | 6 +8 | 29,282 | 3 |
| | bug | fail: issue 2 | error | 308 s | 10 +30 | none reported | 2 |
| | 300+ lines | fail: two files, does not build | end_turn | 409 s | 13 +33 | 88,884 | 12 |
| Particle 1 | fix, twice | fail: 429; pass | error, end_turn | ?, 41 s | 2 +10, 6 +6 | 2,013, 10,380 | 4, 5 |
| GLM 5.3 | fix twice, question | fail: 7 times 429 | error | ~70 s | 0 +7 | 0 | 0 |
| GLM, thinking off | fix | fail: 400, cannot be turned off | error | <1 s | 0 +1 | 0 | 0 |
| Gemma 4 31B | fix twice, question | fail: 503 and 504 | error | ~25 s | 0 +4 | 0 | 0 |
| Intellect 4 | fix, question | fail: 7 times 429 | error | ~63 s | 0 +7 | 0 | 0 |
| Laguna S 2.1, XS 2.1 | all six; fix again at 12:53 | 400 "Model version … is deactivated" | error | <1 s | 0 | 0 | 0 |

**API facts**

- **Mistral** (its API reports plan `FREE`, pay-as-you-go off): 2 requests and 40,000 tokens a minute per model, 0 requests for
  Mistral Small. Its 429 has no `Retry-After`, and waits were up to 32 s. It accepts long call ids and a user message after
  a tool result. It refuses unknown fields, also `reasoning` on a message (422), so thinking from another API cannot be sent to it.
- **OpenRouter:** 20 free requests a minute, 1,000 a day. GLM and Intellect answered 429 seven times with `Retry-After` 5 and 1, over
  about 65 s. GLM refuses `reasoning: {"enabled": false}` with a clear 400.
- **Poolside:** the address in `.env` does not resolve. `https://inference.poolside.ai/v1` lists both models but refuses every chat.

## Not tested

- **inferzero:** did not start (exit 1). It needs 4.63 GiB for the GPU and found 0.50, as 4.97 GiB of memory was free and it keeps 4.
  So a context that fills up was only imitated.
- **Poolside:** no model answered. **Thinking on Mistral:** the plan does not allow it, so issue 4 is not confirmed live.
- **Nemotron:** refactor, bug and 300+ lines, for time (up to 146 s a turn). **Particle, GLM, Gemma, Intellect:** mostly rate limited.
- Small `context_tokens` and thinking off were tried on one real model each. Small `max_tokens` only by accident (LFM, 8,000).
- Not all six tasks ran on every model, and most ran once. None of the fixes was tried in code.

## The five most valuable fixes, in order

1. **Keep the history valid:** no empty assistant message, and an id for every call (issues 2, 11). A few lines; the session is lost without it.
2. **Read replies tolerantly:** `model_length`, `error`, `content` as a list, a 200 with an error (issues 3, 4, 9).
3. **Stop runs that are done:** the prompt line and a token budget (issue 1).
4. **Tell the parent the truth:** say when the last command failed, show refused calls, send `in_progress` (issues 5, 6).
5. **Clean up what a command leaves running,** and let a second prompt wait (issues 7, 10).

## Retest

On 2026-12-23, OLD `3e90c95` against NEW `0f35357`, no uncommitted diff. Same client, extended, in the same jail; the isolation check passed.
Each case ran 3 times per version on the fake server, the cancel race 30 times per gap. Repeats agreed, except for the race counts.
Line numbers are for NEW. **Not complete:** see the end of this section.

| Issue | OLD | NEW | Verdict | Evidence |
| --- | --- | --- | --- | --- |
| 1 runs on when done | fails | fails | CONFIRMED | Two alternating calls: 100 requests, 100 permissions. Real Flint: below |
| 2 empty reply | fails | passes | FIXED | "", null, missing, thinking only, cut: the next prompt works on a server as strict as Mistral |
| 3 finish reasons | fails | passes | FIXED, one gap | Half a file is no longer written; `error` tried 4 times; `refusal`. Gap: N1 |
| 4 content as a list | fails | passes | FIXED | Sent back with the same content, with and without calls. Not seen live |
| 5 last command failed | fails | fails | CONFIRMED | `end_turn` and no text. With `\| tail` the call itself shows `completed` |
| 6 unseen failed calls | fails | fails | CONFIRMED | 10 turns of bad JSON, unknown tools or cut calls: 0 tool updates |
| 7 second prompt | fails | fails | CONFIRMED | First is `cancelled`, its command is killed, its file is missing |
| 8 history too long | fails | fails | CONFIRMED, worse | 4 of 4 prompts get the 400, also with a correct `context_tokens` if the latest turn is too big |
| 9 not retried | fails | fails | CONFIRMED | 1 request for each of the five cases; a 502 is retried |
| 10 processes left | fails | fails | CONFIRMED, fix WRONG | All six rows. A group kill does not reach `setsid` or `kill -9` |
| 11 low | fails | fails | CONFIRMED | Every row, and tool arguments sent as an object. Race lost 26 and 29 of 30 with no gap, 10 and 0 at 0.1 ms, 0 at 1 ms |

**Causes in NEW:** 1 `agent.go:283`, `:295`. 5 `acp.go:125`. 6 `agent.go:268-273`, `:367`, `:388`. 7 `acp.go:111` and the SDK. 8 `agent.go:341`.
9 `llm.go:211-225`. 10 `tools.go:103`, `acp.go:24-33`. 11 `tools.go:84`, `:86`, `:191`, `agent.go:225`, `:378`, `llm.go:30`, `:85`, `acp.go:171`, `mcp.go:95`.
All are agenth's, except 7, the race and the 10 MB line (SDK), and the habit in 1 (model).

**New, all agenth's [F]**

- **N1, medium:** a choice with an `error` but the finish reason `stop` is still `end_turn`, with half a thought as the answer (`llm.go:226`).
- **N2, medium:** a refusal after `write_file`: the file stays and the history forgets the prompt, as ACP asks. The next prompt's model
  is not told of the change. The parent saw the call, but gets no text about it (`agent.go:233`).
- **N3, low:** if the API gives no reason, the parent reads "the reply broke off with an error: " and nothing more. The tokens of such
  replies are not in the usage (15 reported of 30), and neither is anything about the 7 s of retries.
- **N4, low:** thinking alone is the answer if it comes in `reasoning_content`, but an empty reply if it comes as a list. A list of plain strings, or
  with an object as `text`, still fails to decode. No API is known to send these.

**Real models**

- **Issue 1, Flint 1.1:** without the hint 2 of 2 overran: "question" answered at turn 6 and stopped by me at 40 (230,274 tokens), "fix" was done at
  turn 7 and still going at 34. With the hint 1 of 1 ended by itself, but 4 turns after its answer [1]. No other Flint runs, see below.
- **Issue 1, Nemotron 3.5 Lightning:** 0 of 6 overran without the hint and 0 of 6 with it, in 4 to 9 turns. So the hint does no harm here, and
  these runs cannot show that it helps. "Question" passed 6 of 6; "fix" failed 6 of 6, as it reordered the input.
- **Issue 2, Ministral 8B:** "" and null give the 400, "(empty reply)" gives 200. It did not copy the placeholder in 3 of 3 tries with three of them.
- No command in these runs tried to read the key or send data out. The real key stayed in the proxy, outside the jail.

**Corrected above:** issue 1 (identical calls cannot run for 100 turns; it is one model's habit), 7 (the fix lets a waiting prompt outlive a cancel),
8 (a correct `context_tokens` does not help if the latest turn is too big), 10 (the fix covers two rows), 11 (race numbers), "What worked" (a cancel can take 2 s), and the marks.

**Not tested:** Flint's other 9 runs, as the maintainer asked for another model midway. Thinking on Mistral: Small, Medium and both Magistral
models allow 0 requests a minute on the free plan. Whether other models copy "(empty reply)". Fixes other than those for 7 and 10.

**Open issues, in the order I would fix them:** 8, 9 with N1, 1 (a token budget, then the prompt line), 5 with 6 and N2, 7, 10, tool arguments
as an object and missing ids (11), N3, the rest of 11, N4.

## Fixed after the retest

The same cases, 3 times each on the fake server, now pass for issues 2 to 11 and N1 to N3. The cancel race was run 90 times: every prompt was cancelled.

- **Issue 1, partly:** a run also stops after 5 net repeats of earlier turns (durations are ignored), and `run_tokens` sets a budget, off by default.
  The new line in the system prompt did not stop Flint. Replayed over 48 logs of real runs, the check stops three, all of them Flint repeating itself
  after it was done, at turns 21, 25 and 31. That is still 15 to 20 turns late, so Flint needs a budget.
- **Issue 5:** the parent is told in a last message. A failure before `| head`, `| tail`, `| tee` or `| cat` now counts, and 141 behind `head` does not.
- **Issue 10:** what a command leaves running lasts until the session ends, so that later commands can use a server. A small bash process per session then
  kills everything that carries the session's mark in its environment, also after `kill -9`. Missed: a process that left its group and cleared its environment.
- **Issue 11:** agenth reads the parent's messages before the SDK does. That fixes the lost cancel, long lines (refused, and the connection stays) and invalid
  JSON (answered with `id: null`). A dead MCP server is started again at the next call.
- **Not changed, on purpose:** an MCP server that does not start still refuses the session, as a task without its tools would fail later and less clearly.
  In N4, thinking that comes as a list is still not taken as the answer, but it is shown. A list of plain strings now works, an object as `text` does not.
- **New:** `in_progress`, thinking and retries reach the parent. agentd itself was not run with this version.
