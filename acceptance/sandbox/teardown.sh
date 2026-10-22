#!/usr/bin/env bash
# Stop and remove everything a run created: the copied room's server (inside the sandbox), the Web UI client, the
# sandbox holder, the candidate worktree and the run dir with the copied data. Evidence in teamup-logs is kept.
set -uo pipefail
run=${1:?run dir}
here=$(cd "$(dirname "$0")" && pwd)
repo=/home/foo/Documents/Project/agent-teamup
[[ $run == /tmp/claude-tester-uiacc* ]] || { echo "refusing to remove $run" >&2; exit 1; }
if [[ -s $run/ns-holder.pid ]] && kill -0 "$(cat "$run/ns-holder.pid")" 2>/dev/null; then
  (cd "$run/proj" 2>/dev/null && "$here/ns.sh" "$run" teamup server down --force) || true
  # Match by executable path, never by command line (a command line can be this script's own caller).
  for exe in /proc/[0-9]*/exe; do
    target=$(readlink "$exe" 2>/dev/null) || continue
    [[ $target == "$run"/* ]] || continue
    pid=${exe#/proc/}; pid=${pid%/exe}
    kill "$pid" 2>/dev/null
  done
  kill "$(cat "$run/ns-holder.pid")" 2>/dev/null
fi
sleep 1
git -C "$repo" worktree remove --force "$run/src" 2>/dev/null; git -C "$repo" worktree prune
rm -rf -- "$run"
left=0
for exe in /proc/[0-9]*/exe; do [[ $(readlink "$exe" 2>/dev/null) == "$run"/* ]] && left=$((left + 1)); done
echo "processes left with executables in $run: $left"
[[ -e $run ]] && echo "run dir still present: $run" || echo "removed $run"
