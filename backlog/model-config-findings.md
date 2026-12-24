# Findings: how agenth's config describes a model

Research and experiments of 2026-12-23, for [the spike](spike-model-config.md). agenth's code
was not changed. A prototype on a throwaway copy ran the recommended format. The format and the
four changes for every model are in agenth since, so "today" below means before them.

Evidence marks: **[T]** tested here, **[D]** official docs, **[S]** source code. Anything else says so.

## Recommendation

**Format A, with three additions.** A profile stays a URL and a key. Its `context_tokens` and
the new `params` are defaults for every model on that URL. `models.<name>` replaces them for one
model. A name can be an alias, with the real id in its own `model`.

```json
{
  "profiles": {
    "openrouter": {
      "base_url": "https://openrouter.ai/api/v1",
      "api_key": "your-key",
      "model": "nvidia/nemotron-3-ultra-550b-a55b:free",
      "context_tokens": 200000,
      "models": {
        "z-ai/glm-5.3:free": {
          "params": { "max_tokens": 32000, "reasoning": { "effort": "low" } }
        },
        "nvidia/nemotron-3-ultra-550b-a55b:free": {
          "params": { "max_tokens": 16000, "reasoning": { "effort": "medium" } }
        },
        "nemotron-quick": {
          "model": "nvidia/nemotron-3-ultra-550b-a55b:free",
          "params": { "max_tokens": 16000, "reasoning": { "enabled": false } }
        }
      }
    },
    "local": {
      "base_url": "http://127.0.0.1:8090/v1",
      "model": "Qwen3.5-9B-IQ4_XS",
      "context_tokens": 10000,
      "params": { "max_tokens": 4096, "thinking_token_budget": 512 }
    }
  }
}
```

`agenth -profile openrouter` uses Nemotron with thinking. Adding `-model nemotron-quick` uses it
without, and `-model z-ai/glm-5.3:free` switches to GLM with its own settings.

**Do not ship `params` alone.** With inferzero, an output limit makes agenth write half a file
and carry on (see [Cut tool calls](#cut-tool-calls)). Detecting that belongs in the same version.

### What the additions to A fix

1. **One model, two ways.** With the model id as the key there can be only one entry per model.
   An alias with its own `model` solves it, as opencode (`modelID`) and LiteLLM (`model_name`) do.
2. **Local models under agentd.** agentd refuses a placeholder in a JSON key **[T]**, so
   `"models": {"{{model}}": ...}` cannot be generated. Settings on the profile itself can.
3. **The simple case.** One model on one URL needs no `models` at all, so every profile that
   works today keeps working and means the same.

### Why the others lost

| Format | Works with agentd unchanged | One model, two ways | Main problem |
| --- | --- | --- | --- |
| **A + additions** | Yes **[T]** | Alias | Two levels to learn |
| A as proposed | Remote yes, local only with the model's name written out | No | See above |
| B. Rules matching URL and model | Only as a top-level list, so every rule is copied to every run | No: both ways match the same rule | Order and wildcards decide, and a rule that matches nothing is silent |
| C. `providers` + `profiles` | Works, **but copies every provider's key into every run [T]** | Yes | Leaks keys |
| D. opencode's format | Same leak as C | Yes, `variants` | Provider, model and variant are merged deeply. More code, and harder to predict |
| Flat: today's profile + `params` | Yes | Yes, two profiles | `-model` keeps the first model's params |

The three cases in each losing format, shortened (`P…` stands for a `params` object):

```text
B  rules: [ {url: openrouter, model: "z-ai/*", P1}, {url: openrouter, model: "nvidia/*", P2},
            {url: local, model: "*", P3} ]                    two ways: not possible without a name
C  providers: { or: {url, key}, local: {url} }
   profiles:  { glm: {or, id, P1}, nemo: {or, id, P2}, quick: {or, id, P4}, qwen: {local, id, P3} }
D  providers: { or: {url, key, models: { glm: {id, P1}, nemo: {id, P2, variants: {quick: P4}} }}, ... }
Flat  profiles: { glm: {url, key, id, P1}, nemo: {url, key, id, P2}, quick: {url, key, id, P4}, ... }
```

**The flat format is the close runner-up.** It needs one field and no lookup, and it matches the
README's "one adapter file per profile". It loses on `-model`: agentd always passes the `model:`
of its own config, and changing that line would send the old model's params to the new one. That
is a hard failure, not a detail: turning thinking off works for Nemotron and is a 400 for GLM **[T]**.
It also repeats the key once per model. If you never expect to change models with `-model`, flat
is less code and enough.

### One constraint in the spike is wrong

The spike says a shared section elsewhere in the file would not reach the jail. **It does.** agentd
filters only the entries inside `under`, and copies the file's other top-level fields as they are
(`internal/agent/acp/adapter_home.go`, `writeLogin`, and its adapter guide). Run through that code,
a top-level `providers` object arrived complete, with its key **[T]**. So C would work, but its
keys would be readable by the commands of every run. That is why C lost, not missing data.

## Rules

**Precedence**, for each of `context_tokens` and `params` separately:

1. the entry in `models` whose key equals the chosen name exactly
2. the profile
3. agenth's default (100,000 context tokens, no params)

The chosen name is `-model`, else the profile's `model`. An entry's `params` **replaces** the
profile's, and is never merged with it. `"params": {}` means none. Merging looks convenient but
creates invalid requests: OpenRouter refuses `reasoning` with both `effort` and `max_tokens` **[D]**,
and a merged config can hold both when no single place in the file does.

**Names** are compared as whole strings. No wildcards and no parsing, so `/` and `:` need no rule.

**A model that is not listed** is sent as written, with the profile's settings. That is what
`-model` does today. If the profile has `models`, print a line on stderr saying the name is not
listed, since it may be a misspelled alias (the API then refuses it).

**`params` is copied into the request body unchanged.** agenth names no setting of its own.
There is nothing common to translate to: the switch for thinking alone has four shapes in the
quirk table, and an API ignores the wrong one in silence.

**Protected fields:** `model`, `messages`, `tools`, `stream` and `n` in `params` are an error.
They are refused before anything is sent **[T]**. agenth sets the first three, cannot read a stream, and reads only one choice. No other agent
examined guards these. Everything else is allowed.

**Errors:** an unknown field outside `params` stays an error, also inside `models` **[T]**. All
entries of the *chosen* profile are checked, and values in other profiles are not.

**A typo inside `params` cannot be caught.** OpenRouter and inferzero both accepted `max_token` and
an invented field without a word **[T]**. Two cheap helps: print the params in use on the
`working (model …)` line, and show output tokens in the run log the backlog already plans.

**Headers:** not needed. No model tested or researched requires one for plain chat with a key.

**Without a file:** no new variable. An adapter can write the file, and this ran through agentd's
code with numbers and booleans intact **[T]**:

```yaml
# ~/.agentd/adapters/agenth-local.yaml
command: agenth
args: [-profile, local]
model: { endpoint: "127.0.0.1:8090" }
files:
  - path: .agenth/config.json
    json:
      profiles:
        local:
          base_url: "{{model_url}}/v1"
          model: "{{model}}"
          context_tokens: 10000
          params: { max_tokens: 4096, thinking_token_budget: 512 }
tools: { content_fields: [new] }
```

The `AGENTH_*` variables stay for simple cases and get no params.

## What agenth should do for every model

These need code, because no config can express them, but none of them is specific to one model.

1. **Send thinking back as it came.** Keep `reasoning`, `reasoning_content`, `reasoning_details` on
   the assistant message and `extra_content` on each tool call, and return those that were present,
   on every later request. An empty string counts as present. Required by DeepSeek and by Gemini 3
   and 4, recommended by Poolside, accepted by every model tested. It costs prompt tokens.
2. **Read the answer from `reasoning` as well as `reasoning_content`** when `content` is empty. agenth
   reads only the second. OpenRouter, Ollama and vLLM use the first.
3. **Do not run a cut tool call.** See the next section.
4. **Show the error in a 200 reply.** OpenRouter can answer 200 with `error` and no `choices` **[D]**.
   agenth then says only "response has no choices".

### Cut tool calls

Each model was asked to write a 40-line file with a limit of 120 output tokens **[T]**:

| | `finish_reason` | The call | What agenth does today |
| --- | --- | --- | --- |
| Qwen3.5 9B, inferzero | `tool_calls` | **Valid JSON, text cut in the middle** (also at a limit of 300) | **Writes the half file and carries on** |
| Nemotron 3 Ultra, OpenRouter | `tool_calls`, with `native_finish_reason: "length"` | Broken JSON (twice) | Tells the model its arguments are not valid JSON, not that they were cut |
| Gemma 4 26B, OpenRouter | `length` | No call | Stops with "cut at its token limit" |

agenth looks at `finish_reason` only when there are no tool calls. The rule should be: a reply with
tool calls is cut if `finish_reason` or `native_finish_reason` is `length`, or if `completion_tokens`
has reached the `max_tokens` or `max_completion_tokens` in `params`. Then run none of its calls, and
answer each with an error that says the reply was cut.

inferzero's source shows why: `tools/server_chat.h:1109` (at `05ed98d2`) overwrites `length`. By that
code it also happens with no limit set, when the context fills up, and then agenth gets no sign
at all. That needs a fix in inferzero.

## Quirks

| API and model | Quirk | Evidence | Handled by |
| --- | --- | --- | --- |
| OpenRouter, all | Thinking: `reasoning: {effort \| max_tokens \| enabled}`, or `reasoning_effort` | [T] [D][or-r] | config |
| OpenRouter, GLM 5.3 and Flint 1.1 | Thinking cannot be turned off: 400 "Reasoning is mandatory" | [T] | config, per model |
| OpenRouter, Nemotron 3 Ultra | `enabled: false` or `effort: none` works: 482 output tokens became 3 | [T] | config |
| OpenRouter, Nemotron 3 Ultra | `reasoning.max_tokens` is a 400, though `/models` says `supports_max_tokens: true` | [T] | config: use `effort` |
| OpenRouter, Gemma 4 26B | Does not think unless asked. `reasoning.max_tokens: 100` turned it on and it used 1,446 and 1,817 | [T] | config: do not rely on a budget |
| OpenRouter, all | A setting the provider lacks is ignored, unless `provider.require_parameters` is true | [D][or-p] | config |
| OpenRouter | Invented fields are ignored. A bad *value* for a known field is a 400 | [T] | nobody |
| OpenRouter, Gemma 4 26B | A tool call carries an encrypted `reasoning_details` even with no thinking. Leaving it out worked here | [T] | code, for every model |
| OpenRouter, free models | Long 429, 503 and 504 spells from the shared pool | [T] | agenth retries already |
| Poolside, Laguna | Thinking is on. Off with `chat_template_kwargs: {enable_thinking: false}` | [D][ps] | config |
| Poolside, Laguna | `reasoning_content` should be sent back | [D][ps] | code, for every model |
| Poolside, all | An outage was a **400** ("Model version … is deactivated"), so agenth would not retry | [T] | leave it: a 400 is final |
| DeepSeek | With `tools`, all earlier `reasoning_content` must be sent back, or 400 | [D][ds] | code, for every model |
| DeepSeek | Thinking: `thinking: {type: disabled}`, or `reasoning_effort` | [D][ds] | config |
| Gemini 3 and 4 | Tool calls need their `extra_content.google.thought_signature` back, or 400 | [D][gem] | code, for every model |
| OpenAI, GPT-5.4 and later | Tools only work here with `reasoning_effort: "none"` | [D][oai] | config |
| OpenAI, some GPT-6 models | Tools need the Responses API | [D][oai6] | not supported |
| OpenAI, reasoning models | `max_tokens` is refused, `max_completion_tokens` is needed | [D][oaic] | config |
| Anthropic compatible API | `reasoning_effort` is ignored, thinking is never returned, and there is no prompt caching | [D][ant] | config: `thinking` |
| Ollama | Context is 4,096 below about 24 GiB of VRAM, and older messages are **dropped in silence** | [S][oll] | `context_tokens` below it, and `OLLAMA_CONTEXT_LENGTH` on the server |
| Ollama | `reasoning_effort` works. `think` and `chat_template_kwargs` are ignored on `/v1` | [S][oll] | config |
| llama.cpp | `reasoning_effort: none` or `chat_template_kwargs`. Budget: `thinking_budget_tokens` | [S][lcp] | config |
| vLLM | `tools` is refused unless the server runs with `--enable-auto-tool-choice` and a parser | [S][vl] | whoever runs the server |
| inferzero, Qwen3.5 9B | Off: `enable_thinking: false`, `chat_template_kwargs`, or `reasoning_effort: none`. OpenRouter's `reasoning` object is **ignored** | [T] | config |
| inferzero, Qwen3.5 9B | `reasoning_effort: low` was still thinking at 1,000 tokens, like the default. `thinking_token_budget: 50` ended it early | [T] | config |
| inferzero, Qwen3.5 9B | Even bad values are accepted: `temperature: "hot"`, `reasoning_effort: "banana"` | [T] | nobody |
| inferzero, Qwen3.5 9B | A prompt over `--ctx` is a 400, `exceed_context_size_error`, with both sizes | [T] | `context_tokens` |
| Nemotron, Flint, Qwen | Thinking counts towards the output limit. A limit of 30 gave an empty answer and `length` | [T] | config: leave room |
| Nemotron, Flint, Qwen | `max_tokens` and `max_completion_tokens` both work | [T] | config |

## Experiments

| # | Nemotron 3 Ultra (OpenRouter) | Flint 1.1 (OpenRouter) | Qwen3.5 9B (inferzero) | Gemma 4 26B (OpenRouter) |
| --- | --- | --- | --- | --- |
| 1. agenth's own body, two turns | Works | Works | Works | Works |
| 2. Thinking sent back | Accepted and used: 833 → 865 prompt tokens | Accepted and used: 586 → 594 | Accepted and used: 781 → 815 | Accepted: `reasoning` is used (506 → 518), `reasoning_details` adds no tokens |
| 3. Off / limited | Off works, budget is a 400 | Off is a 400. A budget of 100 gave 140 | Off works, budget works | Off by default, budget not honored |
| 4. Low output limit | Both names | Both names | Both names | `max_tokens` not reached, the other name got a 504 |
| 5. Invented field, misspelled field | Silence | Silence | Silence | Not run |
| 6. Prompt over the context | – | – | 400 with both sizes | – |
| 7. Fix a failing Go test | Passed in 24 s, 7 turns | Passed in 93 s, 5 turns | Passed in 107 s, 10 turns | Not run |

In 2, a long thinking text was also sent back under each name. Nemotron, Flint and Qwen counted all of it
under both `reasoning` and `reasoning_content`. Gemma did under `reasoning`; the other try got a 503.

GLM 5.3 answered no chat request: it was rate limited all along. Only its refusal to turn thinking off
was seen, since OpenRouter checks that first.

**The prototype** ran the recommended format on the same Go task: it passed with four entries, Nemotron
(26 s), `nemotron-quick` (20 and 26 s), Flint (98 s) and local Qwen (258 s, 16 turns). The local run was
slower than with no settings (107 s, 10 turns). One run each cannot say whether the thinking budget is why.

The format and rules 1 and 2 above took about 50 more lines, and agenth's tests pass, except
`TestSandbox`, which also fails unmodified when run from under `/tmp`.

## First version, and later

**First version**, done after this research:

- [x] `params` and `context_tokens` on the profile and in `models`, with aliases and protected fields
- [x] Refuse to run cut tool calls
- [x] Send thinking back, and read `reasoning`
- [x] The params on the status line, and the note for a model that is not listed
- [x] README: the example above, and the generated profile for local models

**Later**, when something needs it:

- Reading the context size from the API: `context_length` (OpenRouter, Poolside, inferzero),
  `meta.n_ctx` (llama.cpp, inferzero), `max_model_len` (vLLM), `context_window` (DeepSeek). Ollama's
  `/v1` does not report it. Every API names it differently, and a number in the config is enough.
- Dropping old thinking when the history grows. `trim` shrinks only tool results, and DeepSeek wants
  the thinking kept.
- Limits from [models.dev](https://models.dev) (MIT licence, 7.4 MB). It covers 12 of the 14 free
  OpenRouter models, but its output limits differ from OpenRouter's for two of them.
- `api_key_env`, headers, wildcards, merging, streaming, the Responses API.

## Not tested, and what would change this

- **Only two APIs answered, not the three the spike asked for.** Poolside lists both Laguna models as
  available, but every chat request failed, and its two older names are gone. Nothing about
  Laguna beyond that outage was observed.
- DeepSeek, Gemini, OpenAI, Anthropic, Ollama, llama.cpp and vLLM are from docs or source only. The
  prototype's `extra_content` was never sent to Gemini.
- GLM 5.3 never answered, so its settings in the example come from OpenRouter's `/models` only.
- Free models change. The numbers above describe one day, and mostly one request each.
- The generated local profile was checked in agentd's code, not in a full agentd run.

The recommendation would change if:

- `-model` is never used to switch models: then the flat format is enough.
- An API refuses a thinking field it sent itself: then rule 1 needs a switch per model.
- agentd stops copying other top-level fields, or keys move out of the file: then C becomes the least
  repetitive choice.

[or-r]: https://openrouter.ai/docs/guides/best-practices/reasoning-tokens
[or-p]: https://openrouter.ai/docs/guides/routing/provider-selection
[ps]: https://docs.poolside.ai/api/openai-api-examples
[ds]: https://api-docs.deepseek.com/guides/thinking_mode
[gem]: https://ai.google.dev/gemini-api/docs/thought-signatures
[oai]: https://developers.openai.com/api/docs/guides/migrate-to-responses
[oai6]: https://developers.openai.com/api/docs/guides/latest-model/gpt-6-astra
[oaic]: https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create
[ant]: https://platform.claude.com/docs/en/cli-sdks-libraries/libraries/openai-sdk
[oll]: https://github.com/ollama/ollama/blob/4594b8a/server/routes.go#L2638-L2648
[lcp]: https://github.com/ggml-org/llama.cpp/blob/d483d45/tools/server/server-common.cpp#L1697-L1752
[vl]: https://github.com/vllm-project/vllm/blob/cb6027f/vllm/renderers/online_renderer.py#L339-L350
