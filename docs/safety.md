# Safety

With `-p` and `-f` nobody approves commands, so `bash` runs in a
[bubblewrap](https://github.com/containers/bubblewrap) sandbox (Linux):

- It can write only to the working directory and a private `/tmp`. It can read
  the rest of the disk, so your toolchains work.
- It has no network. `-net` allows it, for tasks that download packages; a
  command could then also send out files it can read.
- If the sandbox cannot run, agenth stops. `-no-sandbox` runs commands with your
  user's full rights, for example inside a container or on macOS.
- It cannot read `~/.agenth/config.json`, where your API keys are. If that file is
  inside the working directory, agenth stops. This is for a file that is there when
  agenth starts: one created during the run is not hidden.

The sandbox does not cover:

- ACP sessions. There the parent is asked before each call, except for `read_file` and
  for tools it has chosen to always allow in that session. agentd also runs agenth in
  its own jail.
- MCP servers.
- `read_file` in ACP sessions and with `-no-sandbox`: it can read your profiles
  if they are inside the working directory.
- Secrets in files `bash` can read, such as `~/.aws`: what it prints goes to the
  model. Without the sandbox, a command can also find hidden variables.
- A command that uses up memory or processes on purpose. The
  [limits](behavior.md#tools-and-mcp) are for accidents, and a command can raise them.
- Files changed in the working directory, such as build scripts or `.git/hooks`,
  when you run them yourself later.
- Local services that listen on a socket file outside `/run` and `/tmp`.
