# room-ui-scale efficiency harness

Measures the page, the room server and the terminal on a scratch copy of a room, at 1x and 10x history.
Test-only; tester-owned. Everything runs inside the bubblewrap sandbox (`acceptance/sandbox/ns.sh`), so a copy
of the live room never reaches the live room. Never point it at a live room.

Layout: a *run dir* `<run>` is a scratch room (its own `bin/`, `proj/`, room database). Output goes to
`$EVIDENCE_DIR` (default `teamup-work/logs/room-ui-scale`), one folder per run dir name.

## Scripts
- `ns.sh <run> <cmd...>`: run a command in the run dir's sandbox (cwd `<run>/proj`).
- `runjs.sh <run> <script.mjs> [args]`: copies the `*.mjs`/`*.sh`/`*.py` here to `<run>/h` and runs the script with node
  in the sandbox (the sandbox only sees the run dir).
- `scale10.py <room.sqlite3> <attachments-dir> [factor=10]`: grows a **stopped** room copy to N times its history from its
  own message shapes (recipients, receipts, attachments, mentions, question forms). Writes `shape.json`.
- `pair.mjs`: pairs the Web UI browser profile (writes `storage-<viewport>.json`). Needs the room and `teamup open` running.
- `page.mjs <desktop|phone> <label> [actions|all] [repeats]`: page actions in Chromium + CDP. Actions:
  `open_channel scroll_back type_send switch_channels arrivals hidden_return search attachments questions settings
  resize_panels add_agent idle`. Records CPU/script/layout/style time, heap and DOM after GC, long tasks, requests by
  route, single-message GETs, optional JS profile. Output: `<evidence>/<run>/page-<label>-<action>-<viewport>.json`.
  Env: `PROFILE=1` (JS CPU profile per action), `IDLE_MIN=10` (idle minutes), `NOWRAP=1` (no timer wrappers).
  Soak (kept memory): `page.mjs desktop soak-x settings 40` repeats one action 40 times.
- `summarize.py <label>`, `summarize2.py`: 1x vs 10x tables from the page JSONs (paths are `teamup-work/logs/room-ui-scale`).
- `serverburst.sh <run> <label> [n=200] [streams=4]`: burst of messages while a CPU profile runs (page closed).
- `serveridle.sh <run> <label> [minutes=10]`: server CPU/RSS per minute, then goroutine and idle CPU profiles.
- `term.py <run> <label>`: terminal commands (wall, CPU, RSS over 5 repeats; menu driven through a pty).
- `send-burst.sh`, `explore.mjs`, `probe*.mjs`, `leasetest.mjs`, `reloadtest.mjs`, `blockprobe.mjs`: investigation probes
  (page refusal `replaced`, lease behaviour); not part of the matrix.

## Start a room
The room needs `TEAMUP_PROFILING=1 teamup start` for profiles (`teamup check profile cpu|heap|allocs|goroutine`).
Start the room, then `teamup open` (setsid, output to `<run>/webui.out`; an xdg-open stub writes `<run>/launch-url`),
then `runjs.sh <run> pair.mjs`. Stop the room before `teamup install` or `scale10.py`.

## SQL trace
`sqltrace.patch.txt` is a **scratch-build-only** patch (product code: `internal/storage`): a driver wrapper that logs every
statement with duration, rows and EXPLAIN QUERY PLAN to `TEAMUP_SQLTRACE=<file>`. Apply it to a scratch worktree, build, and
never commit it. It is a diff of `storage.go` followed by the full new file `internal/storage/zz_trace.go`.

## Known limits
Chromium only. The page may be refused with 401 `replaced` in sessions of a minute or more; the harness flags
reloads. A fresh page per action avoids it for short runs.
