#!/usr/bin/env bash
# run a command inside the scratch room's sandbox. Usage: ns.sh <run> <cmd...>
export EVIDENCE_DIR=${EVIDENCE_DIR:-/home/foo/Documents/Project/teamup-work/logs/room-ui-scale}
run=$1; shift
cd "$run/proj" && exec /home/foo/Documents/Project/agent-teamup/acceptance/sandbox/ns.sh "$run" "$@"
