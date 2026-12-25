# Configuration

agenth takes its model from environment variables or from a profile. `agenth -h` lists all options.

## Environment variables

| Variable | Meaning |
| --- | --- |
| `AGENTH_MODEL` * | Model name. Required without `-profile` or `-model` |
| `AGENTH_API_KEY` * | Key for the model API, if it needs one |
| `AGENTH_BASE_URL` * | OpenAI-compatible API, `https://api.openai.com/v1` by default |
| `AGENTH_CONTEXT_TOKENS` * | Drop old tool results past about this size, 100000 by default |
| `AGENTH_RUN_TOKENS` * | Stop a run once it has used this many tokens. No limit by default |
| `AGENTH_RUN_SECONDS` * | Stop a run after this many seconds. No limit by default |
| `AGENTH_PASS_ENV` | More variables that commands may see, as `A,B` |

Those marked * are ignored with `-profile`.

## Profiles

To switch between models, put them in `~/.agenth/config.json` (`chmod 600` it, as
it holds keys) and pick one with `agenth -profile strong -p "..."`:

```json
{
  "profiles": {
    "local":  { "base_url": "http://localhost:11434/v1", "model": "your-model", "context_tokens": 30000 },
    "strong": { "base_url": "https://api.example.com/v1", "model": "big-model", "api_key": "your-key" }
  }
}
```

A profile with a key needs a `base_url`. `-model` overrides the profile's model. The model settings in the environment
are ignored with `-profile`, so a key never goes to another profile's URL.

## Settings per model

`params` holds more fields for the request, such as output limits and thinking.
They differ between APIs, so agenth sends them as they are. `models` gives one
model its own settings, under its id or under a name you choose:

```json
{
  "profiles": {
    "openrouter": {
      "base_url": "https://openrouter.ai/api/v1",
      "api_key": "your-key",
      "model": "nvidia/nemotron-3-ultra-550b-a55b:free",
      "context_tokens": 200000,
      "params": { "max_tokens": 16000 },
      "models": {
        "quick": {
          "model": "nvidia/nemotron-3-ultra-550b-a55b:free",
          "params": { "max_tokens": 16000, "reasoning": { "enabled": false } }
        }
      }
    }
  }
}
```

`agenth -profile openrouter -model quick` uses the same model without thinking.

- The `params`, `context_tokens`, `run_tokens` and `run_seconds` of an entry replace the profile's. They are
  never merged, so repeat what you want to keep. `"params": {}` means none,
  and so do `"run_tokens": 0` and `"run_seconds": 0`. `"context_tokens": 0` counts as not set.
- A model that is not listed gets the profile's settings.
- `model`, `messages`, `tools`, `stream` and `n` cannot be in `params`.
- agenth always streams, with `stream_options: {"include_usage": true}`. `params` can replace `stream_options`,
  but without the usage `run_tokens` has nothing to count. If an API answers with a 400 or 422
  about that, each request is made again without streaming.
- Many APIs ignore a misspelled field in `params` without an error. agenth prints
  the params in use when it starts, so check them there.
- Thinking usually counts towards the output limit, so leave room for it.

## Provider quirks

agenth translates no settings between APIs. This is what was found on 2026-12-23, and it may have changed
since. **[T]** was tested with agenth, **[D]** is from official docs, **[S]** from source code.
"Config" means `params`, unless the row says otherwise.

| API and model | Quirk | Evidence | Handled by |
| --- | --- | --- | --- |
| OpenRouter, all | Thinking: `reasoning: {effort \| max_tokens \| enabled}`, or `reasoning_effort` | [T] [D][or-r] | config |
| OpenRouter, GLM 5.3 and Flint 1.1 | Thinking cannot be turned off: 400 "Reasoning is mandatory" | [T] | config, per model |
| OpenRouter, Nemotron 3 Ultra | `enabled: false` or `effort: none` works: 482 output tokens became 3 | [T] | config |
| OpenRouter, Nemotron 3 Ultra | `reasoning.max_tokens` is a 400, though `/models` says `supports_max_tokens: true` | [T] | config: use `effort` |
| OpenRouter, Gemma 4 26B | Does not think unless asked. `reasoning.max_tokens: 100` turned it on and it used 1,446 and 1,817 | [T] | config: do not rely on a budget |
| OpenRouter, all | A setting the provider lacks is ignored, unless `provider.require_parameters` is true | [D][or-p] | config |
| OpenRouter | Invented fields are ignored. A bad *value* for a known field is a 400 | [T] | nobody |
| OpenRouter, Gemma 4 26B | A tool call carries an encrypted `reasoning_details` even with no thinking. Sending it back and leaving it out both worked | [T] | code: agenth sends it back |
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
