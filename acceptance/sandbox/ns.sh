#!/usr/bin/env bash
# Run a command inside the acceptance sandbox of <run-dir>. The first call starts a bubblewrap holder with its own
# user, network, IPC and mount namespaces; later calls join it with nsenter, so the core, the Web UI and the browser
# share one isolated network (own loopback, own abstract Unix sockets, no route out).
#
# Why bubblewrap: the copy keeps the live room ID, and the core's socket is named after it. A plain user namespace
# leaves "/" owned by an unmapped root, which Teamup's ancestor-ownership checks refuse; bubblewrap's fresh tmpfs root
# is owned by the sandbox user. Only the run dir and the evidence dir are writable; the live project is not mounted.
set -euo pipefail
run=${1:?run dir}; shift
holder=$run/ns-holder.pid
evidence=${EVIDENCE_DIR:-/home/foo/teamup-logs/ui-batch-acceptance}
repo=/home/foo/Documents/Project/agent-teamup
if [[ ! -s $holder ]] || ! kill -0 "$(cat "$holder")" 2>/dev/null; then
  rm -f "$holder"
  binds=(--ro-bind /usr /usr --symlink usr/lib /lib --symlink usr/lib64 /lib64 --symlink usr/bin /bin --symlink usr/bin /sbin
    --ro-bind /etc /etc --proc /proc --dev /dev --tmpfs /tmp --bind "$run" "$run" --bind "$evidence" "$evidence")
  # Browser automation needs Playwright's browsers and the Web UI's node_modules, read-only.
  [[ -d /home/foo/.cache/ms-playwright ]] && binds+=(--ro-bind /home/foo/.cache/ms-playwright /home/foo/.cache/ms-playwright)
  [[ -d $repo/plugins/webui/node_modules ]] && binds+=(--ro-bind "$repo/plugins/webui/node_modules" "$repo/plugins/webui/node_modules")
  # Optional read-only mounts, "source:target" separated by commas (live harness histories for read-only checks).
  IFS=, read -r -a extra <<< "${EXTRA_RO:-}"
  for pair in "${extra[@]}"; do [[ -n $pair ]] && binds+=(--ro-bind "${pair%%:*}" "${pair#*:}"); done
  pidns=()
  # UNSHARE_PID=1: live PIDs are invisible and unsignalable (needed when a copied manager store names live processes).
  [[ ${UNSHARE_PID:-} == 1 ]] && pidns=(--unshare-pid)
  rm -f "$run/ns-info.json"
  setsid bwrap --unshare-net --unshare-user --unshare-ipc "${pidns[@]}" --uid 1000 --gid 1000 --tmpfs / "${binds[@]}" \
    --info-fd 3 sh -c "exec sleep infinity" </dev/null >/dev/null 2>&1 3>"$run/ns-info.json" &
  for _ in $(seq 50); do grep -q child-pid "$run/ns-info.json" 2>/dev/null && break; sleep 0.1; done
  python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["child-pid"])' "$run/ns-info.json" > "$holder"
  [[ -s $holder ]] || { echo "sandbox holder did not start" >&2; exit 1; }
fi
pid=$(cat "$holder")
export HOME=$run/home CODEX_HOME=$run/codex-home XDG_CONFIG_HOME=$run/home/.config XDG_DATA_HOME=$run/home/.local/share \
  XDG_STATE_HOME=$run/home/.local/state XDG_CACHE_HOME=$run/home/.cache PATH=$run/bin:/usr/bin \
  PLAYWRIGHT_BROWSERS_PATH=/home/foo/.cache/ms-playwright
cwd=$(pwd)
# cd inside the sandbox: a working directory inherited from the host isn't reachable through the sandbox's mounts.
nspid=()
[[ "$(readlink "/proc/$pid/ns/pid")" != "$(readlink /proc/self/ns/pid)" ]] && nspid=(--pid)
exec nsenter --preserve-credentials --user --net --ipc --mount "${nspid[@]}" -t "$pid" -- sh -c 'cd "$1" && shift && exec "$@"' sh "$cwd" "$@"
