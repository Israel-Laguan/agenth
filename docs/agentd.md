# Use agenth from agentd

1. Put `agenth` on the `PATH` agentd runs with, or set the agent's `executable`.
2. Add a profile to `~/.agenth/config.json`, as in [Configuration](configuration.md#profiles).
3. Describe it to agentd in one adapter file per profile. For `strong`:

   ```yaml
   # ~/.agentd/adapters/agenth-strong.yaml
   command: agenth
   args: [-profile, "{{login}}", -model, "{{model}}"]
   egress: ["api.example.com:443"]   # the host in the profile's base_url
   login: { file: .agenth/config.json, under: profiles, entries: [strong] }  # in your home directory
   tools: { content_fields: [new] }  # lets agentd's hooks see the text of an edit
   ```

4. Route work to it, and restart agentd:

   ```yaml
   # agentd's config.yaml
   agents:
     coder: { kind: acp, preset: agenth-strong, model: big-model }
   stages:
     exec.turn: { default: coder }
   ```

agentd stops a task after `queue.task_deadline`, 10 minutes by default, and then agenth cannot say
why it was not done. Give the profile a `run_seconds` below that, such as 540, so that agenth stops
first. Each prompt has its own budget, so leave more room if agentd sends follow-ups.

agentd copies only that profile into each run. The model's commands can still
read that one key, so use a key with a spending limit.

Check a new model with agentd's own tasks, from its repository:

```sh
AGENTD_LIVE_MODEL_AGENTH_STRONG=big-model make eval-agents AGENT=agenth-strong RUNS=1
```

**A model on this machine** needs a different adapter, because `localhost` in
agentd's jail is not your machine. agentd forwards one port, and no profile is
used:

```yaml
# ~/.agentd/adapters/agenth-local.yaml
command: agenth
model: { endpoint: "127.0.0.1:11434" }
env:
  AGENTH_BASE_URL: "{{model_url}}/v1"
  AGENTH_MODEL: "{{model}}"
  AGENTH_CONTEXT_TOKENS: "30000"
  AGENTH_RUN_SECONDS: "540"
tools: { content_fields: [new] }
```

To give a local model `params`, let agentd write a profile instead of using `env`:

```yaml
args: [-profile, local]
files:
  - path: .agenth/config.json
    json:
      profiles:
        local:
          base_url: "{{model_url}}/v1"
          model: "{{model}}"
          context_tokens: 30000
          run_seconds: 540
          params: { max_tokens: 4096 }
```

agentd picks an agent by stage and by whether the task changes files, so all its
projects share these routes. The other fields are in agentd's
[adapter guide](https://github.com/Israel-Laguan/agentd/blob/main/docs/acp-adapters.md).

Three things to know about agentd today:

- It refuses the tools of every MCP server but its own, so `-mcp` in `args` does not help.
- Its jail limits the address space of agenth and its commands to 4 GiB (`ulimit -v`), which agenth
  cannot raise. Java does not start with that, and WebAssembly fails in Node. Raise
  `sandbox.agent_limits.address_space_bytes` for such projects.
- Without [this fix](https://github.com/Israel-Laguan/agentd/pull/210) of 2026-12-24, it accepts
  every task the model reports as `completed`, also if agenth says at the end that the last
  command failed or that it stopped the run. With it, such a task goes to a person.
