# Spike: how agenth's config describes a model

| Field | Value |
| --- | --- |
| Type | spike: research and experiments, no change to agenth's code |
| Status | done: see the [findings](model-config-findings.md). What this file says about agenth is how it was before, and its claim about shared sections and the jail turned out wrong |
| Output | `backlog/model-config-findings.md`, ending in one recommended config format |

## Question

One API often serves many models (OpenRouter), and each model has its own quirks.
**What should `~/.agenth/config.json` look like so a user can say "with this URL and
this model, use these settings", and which quirks can such a config not express?**

## What agenth does today

Read `internal/agent/llm.go`, `internal/agent/config.go`, `cmd/agenth/main.go` and the
README's "Profiles" and "Use it from agentd" first.

- A profile has `base_url`, `model`, `api_key` and `context_tokens`. Unknown fields are
  an error, on purpose: a misspelled `base_url` would send the key to the default API.
- The request body is only `model`, `messages` and `tools`. There is no `max_tokens`, no
  sampling or thinking option, no extra header and no streaming.
- `context_tokens` is not sent. It only decides when agenth drops old tool results.
- `-model` replaces the profile's model but keeps its `context_tokens`.
- `reasoning_content` is read only when the answer is empty, and is never sent back.
- A 400 is not retried. A request times out after 10 minutes and is tried up to 4 times.

## Constraints

- **agentd copies one entry.** Its adapter names a file, a top-level key and the entries
  to copy (`login: { file: .agenth/config.json, under: profiles, entries: [strong] }`),
  and passes `-profile` and `-model`. A shared section elsewhere in the file would not
  reach the jail.
- **Local models get no profile today.** agentd forwards one port and sets `AGENTH_*`
  variables. But an adapter can also write files (`files:`) and send a map in `env` as
  JSON, so check whether a generated profile makes a new variable unnecessary.
- Keys stay with their URL, and never go to another one.
- Existing profiles keep working, or the findings say why breaking them is worth it.
- agenth stays small. A quirk is data if possible, and code only if a model agenth should
  support cannot work without it.

## Part 1: research

Use primary sources (official docs, source code) and note the link and date. Mark
anything taken only from a blog, an issue or memory as unverified.

1. **APIs.** For OpenRouter, Poolside, OpenAI, DeepSeek, Gemini's and Anthropic's
   OpenAI-compatible endpoints, Ollama, llama.cpp, vLLM and inferzero, find:
   - output limit: `max_tokens` or `max_completion_tokens`, the default, and whether
     thinking counts towards it
   - thinking: how to turn it on, off or limit it, and which response field holds it
   - whether thinking must, may or must not be sent back in later turns, above all
     between tool calls
   - tool calling: `tool_choice`, parallel calls, limits on JSON Schema
   - unknown request fields: an error, or ignored in silence
   - context size: whether it can be read from the API or set per request
   - required or useful headers, and anything that only works with streaming
   - OpenRouter only: what `/models` says about each model, and provider routing options
2. **Prior art.** How do LiteLLM, aider, opencode, Codex CLI, Cline, Continue and Zed
   describe a provider, a model and its options? For each: the file's shape, what the key
   is, how defaults and overrides combine, how untyped options are passed on, and what
   users complain about. Look at models.dev as a possible source of limits.

## Part 2: experiments

Write a small throwaway script outside the repository. Test at least four models over at
least three APIs, one of them local, and choose models whose documented quirks differ.

| # | Try | Learn |
| --- | --- | --- |
| 1 | Two-turn tool call with exactly the body agenth sends | Does it work with no settings at all? |
| 2 | The same, with thinking sent back, then left out | Is it required, ignored or refused? |
| 3 | Thinking off, on and limited | Which field works, and does the token count confirm it? |
| 4 | A low output limit, under each name | Which is honored, and what does a cut reply look like? |
| 5 | A made-up field, and a misspelled real one | An error, or silence? |
| 6 | A prompt over the context size (local model only) | What does the error look like? |
| 7 | One real task with the `agenth` binary: fix a failing Go test | Does it finish with no settings? |

Repeat a surprising result once before recording it. Save the request and response, with
the key removed, for each quirk the findings rely on.

Already known, for inferzero with Qwen3.5 9B (2026-12-23): 1, 6 and 7 work or fail as its
docs say. Thinking counts towards `max_tokens`. Sending `reasoning_content` back is
optional. `context_tokens` must be below the server's `--ctx`.

## Part 3: compare config formats

Write each candidate out for the same three cases: two OpenRouter models with different
quirks, one local model, and one model used in two ways (quick chat, deep thinking).

- **A. Models inside a profile:** a profile is a URL and key, with `models.<name>` holding
  `context_tokens` and `params`. This is the current favorite, so look for what breaks it.
- **B. A flat list of rules:** each matches a URL and a model, perhaps with wildcards.
- **C. Separate `providers` and `profiles`:** a profile names a provider, model and params.
- **D. The best format found in the prior art,** if it is none of these.

Judge each by: works with agentd unchanged; repetition; the two-ways case; model names with
`/` and `:`; what a typo does; how easily a person or an agent edits it; code needed.

Also decide:

- Is `params` copied as is, or are some settings named by agenth (such as `max_tokens` and
  `thinking`) and translated for each API?
- Which fields may `params` not set? (`model`, `messages`, `tools`, `stream`, `n`?)
- What happens to a model that is not listed?
- Are per-model headers needed?
- How are settings given without a file, as for a local model under agentd?

## Output

`backlog/model-config-findings.md`, at most 300 lines:

- [ ] The recommendation first: the format, a full example, and why the others lost
- [ ] Rules for precedence, unlisted models, protected fields and errors
- [ ] A quirk table: API and model, quirk, source or experiment, and whether config can
      express it, it needs code, or agenth should not support it
- [ ] What agenth should do for every model without being told
- [ ] The smallest first version, and what to leave for later
- [ ] What was not tested, and what would change the recommendation

Stop when four models are tested and the recommendation handles all three cases, or when
more evidence no longer changes it. If two formats are close, show both and ask.

## Rules

- Ask the user which keys to use. Never print, log or commit a key, or put one on a command
  line. Delete copies afterwards.
- Use only free models unless the user agrees to a cost. On OpenRouter these end in `:free`.
- Free models are rate limited: run each API's experiments one at a time, and wait out a 429.
- Start a local model server only if none is running and there is enough memory, and stop it
  at the end. Follow its own docs on GPU errors.
- Send only made-up prompts and code to outside APIs.
- Do not commit or push unless the user asks.

## Out of scope

Implementing the config, changing agentd, choosing the best model, routing between models,
and APIs that are not OpenAI-compatible.
