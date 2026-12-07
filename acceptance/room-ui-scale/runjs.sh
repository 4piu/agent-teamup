#!/usr/bin/env bash
# run a harness script inside the sandbox. Usage: runjs.sh <run> <script.mjs> [args]
# The sandbox sees only the run dir, so the harness is copied to <run>/h first.
run=$1; script=$2; shift 2
here=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$run/h" && command cp -f "$here"/*.mjs "$here"/*.sh "$here"/*.py "$run/h/"
export EVIDENCE_DIR=${EVIDENCE_DIR:-/home/foo/Documents/Project/teamup-work/logs/room-ui-scale}
exec "$here/ns.sh" "$run" env RUN="$run" node "$run/h/$script" "$@"
