# Sandboxed live-room copy (Claude-Tester)

Tester-owned tooling for running a candidate against a read-only copy of the live room (AT-101): `setup.sh` builds and
copies (`VACUUM INTO`, hand migration), `start.sh` starts it in a bubblewrap sandbox (`ns.sh`), `teardown.sh` removes
it. `repl.mjs`/`say.mjs` drive a browser step by step; `relay.mjs` mimics VS Code forwarding; `probe.mjs` measures
core's live-stream count. Evidence goes to `~/teamup-logs/<card>/` (set `EVIDENCE_DIR`), never into this tree.
With `UNSHARE_PID=1`, check for survivors after `teardown.sh` and stop them by PID.
