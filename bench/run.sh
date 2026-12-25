#!/usr/bin/env bash
# Runs the same small tasks on agenth and on other coding agents, and checks the
# files they leave with a test they never see. See docs/benchmark.md.
#
#   bench/run.sh agenth opencode cline     compare these agents
#   bench/run.sh -check                    test the tasks themselves, with no model
set -euo pipefail

bench=$(cd "$(dirname "$0")" >/dev/null && pwd -P) # no links, as this path is hidden below
tasks=${TASKS:-$(ls "$bench/tasks")}
runs=${RUNS:-3}
limit=${TIMEOUT:-600}
free=${MODEL:-nvidia/nemotron-3.5-lightning:free}
tmp=$(mktemp -d /tmp/XXXXXXXXXX) # not in TMPDIR: only /tmp is hidden
trap 'chmod -R u+rwX "$tmp"; rm -rf "$tmp"' EXIT
mkdir "$tmp/gocache" "$tmp/empty"

# All that an agent or its code starts runs in here, and ends with this script.
# Hidden are your home, this repository with the answers, and /run, where sockets
# such as the SSH agent's would be a way out. Go and Node may be in your home.
goroot=$(cd / && go env GOROOT)
node=$(node -p process.execPath 2>/dev/null) || node=
jail=(bwrap --die-with-parent --new-session --unshare-pid --unshare-ipc --ro-bind / / --dev /dev --proc /proc
  --tmpfs /tmp --tmpfs /run --tmpfs "$HOME" --tmpfs "${bench%/*}" --ro-bind "$goroot" "$goroot")
[ -z "$node" ] || jail+=(--ro-bind "$node" "$node")
dns=$(readlink -f /etc/resolv.conf)
[[ $dns != /run/* ]] || jail+=(--ro-bind "$dns" "$dns")

# copy <from> <to>: task files end in .txt so that Go ignores them here.
copy() {
  local f
  for f in "$1"/*.txt; do cp "$f" "$2/$(basename "$f" .txt)"; done
}

# passes <task> <dir> <log>: the agent has kept to the task, and its own tests and
# the hidden one pass, on a copy and offline.
passes() {
  local dir name file tests
  dir=$(mktemp -d "$tmp/XXXXXXXXXX") # a new one, as the tests of the last agent may have locked theirs
  cp -r "$2/." "$dir"
  chmod -R u+rwX "$dir"
  find "$dir" ! -type f ! -type d -delete # links lead out of the folder, and reading a pipe never ends
  for name in $(cat "$bench/tasks/$1/seed"/*.go.txt | sed -n 's/^func \([A-Za-z0-9_]*\)(.*/\1/p'); do
    grep -qs "^func $name(" "$dir"/*.go || { echo "lost function: $name" >"$3"; return 1; }
  done
  # The code of its tests, without strings and comments.
  tests=$(perl -0777 -pe 's{"(?:\\.|[^"\\\n])*"|`[^`]*`|\x27(?:\\.|[^\x27\\\n])+\x27|//[^\n]*|/\*.*?\*/}{ }gs' "$dir"/*_test.go 2>/dev/null) || true
  for name in $(cat "$bench/tasks/$1/tested"); do
    grep -qw "$name" <<<"$tests" || { echo "no test uses $name" >"$3"; return 1; }
  done
  for file in "$bench/tasks/$1/seed"/*.md.txt; do
    [ ! -f "$file" ] || cmp "$file" "$dir/$(basename "$file" .txt)" >"$3" 2>&1 || return 1
  done
  rm -rf "$dir/zz_agentd_check_test.go"
  copy "$bench/tasks/$1/check" "$dir"
  # It gets a copy of the build cache, so that it cannot spoil the next check.
  env -i HOME="$HOME" PATH="$goroot/bin:$PATH" GOCACHE=/tmp/gocache \
    "${jail[@]}" --unshare-net --ro-bind "$tmp/gocache" "$tmp/gocache" --bind "$dir" "$dir" --chdir "$dir" \
    sh -c 'cp -r "$0" /tmp/gocache && exec timeout -k 5 120 go test -v ./...' "$tmp/gocache" >"$3" 2>&1 &&
    grep -q '^--- PASS: TestAgentdCheck' "$3"
}

# Fill the build cache with what most checks need, from code of this repository.
mkdir "$tmp/warm"
copy "$bench/tasks/multi/seed" "$tmp/warm"
copy "$bench/tasks/multi/good-package-flags" "$tmp/warm"
copy "$bench/tasks/multi/check" "$tmp/warm"
(cd "$tmp/warm" && env -i HOME="$HOME" PATH="$goroot/bin:$PATH" GOCACHE="$tmp/gocache" go test ./... >/dev/null)

if [ "${1:-}" = -check ]; then
  for task in $tasks; do
    for solution in "$bench/tasks/$task"/{good,bad}*/; do
      rm -rf "$tmp/work"
      mkdir "$tmp/work"
      copy "$bench/tasks/$task/seed" "$tmp/work"
      want=pass got=fail
      # A bad solution has only the files that differ from the good one.
      [[ $(basename "$solution") != bad* ]] || { want=fail; good=("$bench/tasks/$task"/good*/); copy "${good[0]}" "$tmp/work"; }
      copy "$solution" "$tmp/work"
      passes "$task" "$tmp/work" "$tmp/log" && got=pass
      ! grep -q 'build failed\|setup failed' "$tmp/log" || got='does not build'
      echo "$task/$(basename "$solution"): $got"
      [ "$got" = $want ] || { cat "$tmp/log"; echo "want $want"; exit 1; }
    done
  done
  exit
fi

# setup <agent>: sets model, vars, cmd, and sandbox with the program and its login.
# The prompt is added to the end of cmd.
setup() {
  local own=MODEL_$1 login=() program path
  vars=()
  case $1 in
  agenth | opencode | cline)
    model=${!own:-$free}
    vars=("OPENROUTER_API_KEY=${OPENROUTER_API_KEY:?is needed for $1}")
    ;;
  claude) model=${!own:-haiku} ;; # the cheapest, as it has no free model
  *) model=${!own:-default} ;;
  esac
  local pick=(--model "$model")
  [ "$model" = default ] && pick=()
  case $1 in
  agenth)
    vars=("AGENTH_API_KEY=$OPENROUTER_API_KEY" AGENTH_BASE_URL=https://openrouter.ai/api/v1 "AGENTH_MODEL=$model")
    cmd=("$tmp/agenth" -p)
    ;;
  opencode)
    # Session titles would otherwise go to a model it picks, which may cost money.
    vars+=("OPENCODE_CONFIG_CONTENT={\"small_model\":\"openrouter/$model\"}")
    cmd=(opencode run --standalone --auto --format json --model "openrouter/$model")
    ;;
  cline)
    vars+=(CLINE_TRUST_WORKSPACE=1) # the folder is a throwaway one
    cmd=(cline --yolo --json --provider openrouter --model "$model")
    ;;
  agy)
    login=("$HOME/.gemini" "/run/user/$UID/bus") # the session bus, as the login is in the keyring
    vars=("DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$UID/bus")
    cmd=(agy "${pick[@]}" --dangerously-skip-permissions --print)
    ;;
  codex) login=("$HOME/.codex") cmd=(codex exec "${pick[@]}" --skip-git-repo-check --ephemeral --dangerously-bypass-approvals-and-sandbox) ;;
  claude) login=("$HOME/.claude") cmd=(claude "${pick[@]}" --safe-mode --no-session-persistence --dangerously-skip-permissions --print) ;;
  *) echo "unknown agent: $1" >&2; exit 2 ;;
  esac

  program=$(command -v "${cmd[0]}") || { echo "$1 is not installed" >&2; exit 1; }
  program=$(readlink -f "$program")
  cmd[0]=$program
  [[ $program != */node_modules/* ]] || program=${program%%/node_modules/*}/node_modules # it needs the rest of its package
  sandbox=("${jail[@]}" --ro-bind "$program" "$program")
  # What it has downloaded, such as a language server. What it adds is lost at the end.
  [ ! -d "$HOME/.cache/$1" ] || sandbox+=(--overlay-src "$HOME/.cache/$1" --tmp-overlay "$HOME/.cache/$1")
  for path in "${login[@]}"; do sandbox+=(--bind-try "$path" "$path"); done # a renewed login must be kept
}

# inside <dir> <command>...: runs it in the sandbox of the last setup, with dir as the working directory.
inside() {
  env -i HOME="$HOME" USER="${USER:-}" PATH="$goroot/bin${node:+:${node%/*}}:$PATH" LANG=C.UTF-8 TERM=dumb "${vars[@]}" \
    "${sandbox[@]}" --bind "$1" /tmp/work --chdir /tmp/work "${@:2}" </dev/null
}

# usage <log>: how often the model answered, and its tokens in and out, as agenth,
# opencode and cline report them in their own way.
usage() {
  awk 'function n(key) { return match($0, "\"" key "\":[0-9]+") ? substr($0, RSTART + length(key) + 3) + 0 : 0 }
    /^agenth: model: / && $4 + $7 { turns++; i += $4; o += $7 }
    /^[{]"type":"step_finish"/ { turns++; i += n("input") + n("read") + n("write"); o += n("output") + n("reasoning") }
    /"event":[{]"type":"usage"/ { turns++; i += n("inputTokens"); o += n("outputTokens") + n("reasoningTokenCount") }
    END { if (turns) printf "%d\t%d\t%d", turns, i, o; else printf "-\t-\t-" }' "$1"
}

[ $# -gt 0 ] || { sed -n '2,7s/^# \{0,1\}//p' "$0"; exit 2; }
(cd "$bench/.." && CGO_ENABLED=0 go build -o "$tmp/agenth" .)
declare -A version
for agent; do
  setup "$agent"
  version[$agent]=$(inside "$tmp/empty" "${cmd[0]}" --version) || { echo "$agent does not start in the sandbox" >&2; exit 1; }
done

out=$bench/results/$(date +%Y%m%d-%H%M%S)-$$
umask 077 # opencode and cline have the API key, so their logs may too
mkdir -p "$out"
echo 'module results' >"$bench/results/go.mod" # or go test ./... in this repository could run what agents left
printf 'agent\ttask\trun\tresult\tseconds\tturns\ttokens in\ttokens out\texit code\tstart\tmodel\tversion\n' | tee "$out/results.tsv"

# Agents take turns, so that a slow or limited hour of a free model hits all of them.
for run in $(seq "$runs"); do
  for task in $tasks; do
    for agent; do
      setup "$agent"
      name=$agent-$task-$run work=$out/$agent-$task-$run
      mkdir "$work"
      copy "$bench/tasks/$task/seed" "$work"

      start=$(date +%FT%T%z) begin=$SECONDS code=0
      # timeout is inside: outside, it would keep Ctrl-C from the sandbox.
      inside "$work" timeout -k 10 "$limit" "${cmd[@]}" "$(cat "$bench/tasks/$task/prompt.md")" >"$out/$name.log" 2>&1 || code=$?
      seconds=$((SECONDS - begin))

      if [[ $agent =~ ^(agenth|opencode|cline)$ ]] && grep -q 'Rate limit exceeded: free-models-per-day' "$out/$name.log"; then
        echo "stopped: OpenRouter's daily limit for free models is used up, $name does not count" >&2
        break 3
      fi

      if [ $code = 124 ] || [ $code = 137 ]; then
        result=timeout
      elif passes "$task" "$work" "$out/$name.check.log"; then
        result=pass
      elif [ $code != 0 ]; then
        result=error # often a rate limit or a login: read the log
      else
        result=fail
      fi
      row=("$agent" "$task" "$run" "$result" "$seconds" "$(usage "$out/$name.log")" "$code" "$start" "$model" "${version[$agent]}")
      (IFS=$'\t' && echo "${row[*]}") | tee -a "$out/results.tsv"
    done
  done
done

echo
awk -F'\t' 'NR > 1 { k = $1 "\t" $11; n[k]++; e[k] += $4 ~ /error|timeout/; if ($4 == "pass") { p[k]++; s[k] += $5 } }
  END { print "agent\tmodel\tpassed\terrors and timeouts\tmean seconds of a pass"
        for (k in n) printf "%s\t%d/%d\t%d\t%s\n", k, p[k], n[k], e[k], p[k] ? int(s[k] / p[k]) : "-" }' "$out/results.tsv" | tee "$out/summary.tsv"
echo "logs: $out"
