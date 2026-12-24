# FAQ

## It says "sandbox unavailable: bwrap not found"

Install the `bubblewrap` package. If something else already isolates agenth, such as a container,
use `-no-sandbox` instead. Over ACP bubblewrap is not needed. See [Install](../README.md#install).

## bubblewrap is installed, but the sandbox is still unavailable

The rest of the message is what `bwrap` said. On Ubuntu the usual reason is that AppArmor blocks the
user namespaces it needs. [CI](../.github/workflows/ci.yml) turns that restriction off with
`sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0`. That loosens a protection of the
whole system, so decide whether you want it on your machine.

## Why does it refuse my working directory?

The sandbox makes that directory writable, so it cannot be `/`. It also cannot contain
`~/.agenth/config.json`, where your API keys are. So once you have that file, your home directory
does not work either. Use a project directory.

## Downloads fail in commands

The sandbox has no network. `-net` allows it, but then a command can also send out files it can read.
With `-net`, the caches of Go, npm and Cargo are in the private `/tmp`, so they are gone after the run.

## A command does not see my environment variable

Commands get only basic variables, so that tokens stay out. Name others in `AGENTH_PASS_ENV`, for
example `AGENTH_PASS_ENV=JAVA_HOME,GOPROXY`.

## It printed an answer, but the exit code is 1

The work does not count as done. The last command may have failed, the reply may have been cut at its
output limit, or `-require-change` found no changed file. The last line on stderr says which.

## It stopped because the model repeats itself

The model made the same calls with the same results. This is mostly a sign of a model that is
too small for the task, or of a task that is already done. The exact limits are in
[Limits](behavior.md#limits).

## It says "model reply was cut at its token limit"

Raise the output limit in the profile's `params` (`max_tokens`, or `max_completion_tokens` for some models), or limit the model's thinking, which usually counts
towards the same limit. See [Settings per model](configuration.md#settings-per-model).

## I get 429 errors

agenth tries up to 7 times, which takes about a minute. If the API says how long to wait, it waits that
long before each try, so a run can take much longer. If it asks for more than 5 minutes at once, the run
fails right away. Free models often have long spells like this, so try another model or a paid one.

## My local model forgets the task

The server's context may be smaller than agenth assumes, and some servers, such as Ollama, drop old
messages without an error. Set `context_tokens` below the server's context size, and raise that size
if you can. See [Provider quirks](configuration.md#provider-quirks).

## A setting in `params` has no effect

Many APIs ignore a field they do not know. agenth prints the params in use when it starts, so check the
spelling there, and then whether your provider calls it something else.

## Does it run on macOS or Windows?

It compiles for macOS but is not tested there, and the sandbox needs Linux, so `-p` and `-f` need
`-no-sandbox`. There is no Windows version.
