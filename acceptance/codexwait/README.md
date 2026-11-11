# AT-169 CODEXWAIT tester cases

Changelog: 2026-11-11 — I-1 and A-1 from the frozen CODEXWAIT contract at main c7c7fa775504b5037bd302317f236a571dba7550.

Run from a clean tester-composed checkout. Each proof runs once per applicable
head. Retain the first failure; setup failures are distinct from product failures.
Rex reviews and Theo accepts the final candidate. These cases supply no acceptance
verdict for a later implementation head.

- **I-1 / CW-1–CW-3, CW-10:** `cmd/teamup-core/codexwait_blackbox_test.go`
  starts the actual installed core, room and Codex MCP connector. The test plays
  Codex with trusted thread metadata and appends native lifecycle records. Its
  three isolated scratch-room arms cover approval (`busy → waiting → busy → idle`),
  refusal (`busy → waiting → idle`), and hook replies after explicitly stopping
  the room. The waiting activity has the exact reason and an observation time,
  reaches `GET /v1/members` within one second of starting the permission call,
  and every hook reply is exactly `{}` within one second. No model is used.
- **A-1 / CW-1–CW-3, CW-7 and install hand step:** `native.py` uses real installed
  codex-cli in a private tmux server, a scratch room initialized at the exact
  base, and a disposable Codex profile containing a temporary credential copy
  (hook trust changes settings). A cheap warmup creates native history; the
  base room deliberately enrolls that thread and stores an agent-authored
  message. The real launcher installs the candidate core, refreshes its hooks,
  and resumes the same native thread. The driver chooses **Trust all and
  continue** in Codex's real review dialog. Two cheap native turns request a
  command approval, each held ten seconds, then approved with `y` or refused
  with Esc. During each hold the same member reads Waiting in the real shipping
  desktop page, then Idle after the turn; its ID and pre-install room history
  survive. Diagnostics must report Codex installed and neither native pane may
  contain `Hook failed`. The page observer is only this journey's observation;
  no browser regression suite runs.

I-1 command (with all inherited `TEAMUP_MANAGED_*` variables removed):

```sh
TMPDIR=/var/tmp/cw169 GOMAXPROCS=2 go test ./cmd/teamup-core \
  -run '^TestCodexwaitI1ApprovalActivityBlackBox$' -count=1 -v -timeout=180s
```

Create the short disk-backed `TMPDIR` first. The existing runtime harness removes
its scratch processes and directories. Preserve stdout/stderr with the exact test
commit and its base in the evidence folder.

A-1 command (the evidence path must not exist):

```sh
python3 acceptance/codexwait/native.py \
  --evidence /home/foo/Documents/Project/teamup-work/logs/AT-169/tester/a1-final-head
```

A-1 requires Go, git, Python 3, tmux, the signed-in installed codex-cli, Node,
the repository's existing `@playwright/test` installation and its Chromium.
It builds the exact base from `git archive` and the candidate from the clean
checkout. Model defaults to the previously probed cheap route `gpt-6-luna`
with low effort. No tool or provider substitutes for the native approval.
P-3/P-5 recordings in `teamup-work/logs/AT-169/` supply the native method only.

Evidence contains binary and shipping-asset hashes, exact source heads,
native thread/model/observable token and quota records, hook files, diagnostics,
member samples, native panes, page screenshots and cleanup. Only run-created
sessions, settings, credential copies, processes and scratch folders are removed.
The test branch and evidence remain until delivery handoff/cleanup instructions.
