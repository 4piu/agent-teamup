# AT-209 / P3 storage and connections acceptance (first source)

Tester-owned. Names, paths, modes, texts and codes come only from contract
section A8 (dev-notes `f0153fa`); cases come from the unchanged independent
list (`logs/P3/cases/P3-case-list.md`). Built at product `15ac914f`.

All 17 Ready-requires cases have executable source (see `catalog_test.go`, which
lists each case's tests and the notes on what is not covered). Nothing beyond
the first four has been run. C3/E5
(P7) and C-11 / migrated-copy re-runs (P8) stay release-stage.

Each case uses a fresh folder under `teamup-work/scratch/P3`, a disposable HOME
and XDG set, the core installer directly (not the P1 entry), and scripted HTTP
clients over the room's unix socket. No model, native app, credential or live
room.

Proposed bounded baseline run (needs a heavy-slot grant; one build, four tests,
60 s cap per test, about 5 minutes in all):

```sh
go build -o $S/build/baseline-teamup-core ./cmd/teamup-core
P3_BINARY=$S/build/baseline-teamup-core P3_EXPECTED_SHA256=<sha256 of that file> P3_CONNECTOR_PROTOCOL=none \
P3_SCRATCH=$S go test -tags acceptance -count=1 -timeout 5m \
  -run '^(TestA1FiveFolderLayout|TestA7WrongSchemaRefused|TestC1NewestConnectionWins|TestC7OldConnectorRefused)$' -v ./acceptance/p3-storage
```
(`S=/home/foo/Documents/Project/teamup-work/scratch/P3`)

Expected unchanged-baseline result: all four fail on a product assertion.
A1 on the old folders, C1 on the second connection being refused, C7 on the old
connector being accepted (or refused with another code). A7 may already pass on
the refusal and the unchanged checksum; if so it is recorded as an existing
behaviour that must stay.

Wire facts (contract A9, dev-notes `dea10d5`): `connector_protocol` is the JSON
integer 1; C7 also sends 2 and omits it. The replaced stream ends with
`{"type":"connection.closed","reason":"replaced"}`; the old handle is then
refused with error code `replaced`. For the unchanged baseline build, which
rejects unknown fields, run with `P3_CONNECTOR_PROTOCOL=none`.

Open items: wrong-schema refusal wording is not pinned, so the oracle is
non-zero exit, a message naming "schema", and an unchanged SHA-256. The A7
session-manager half (start the real plugin with no workers, then swap a copy
with another schema) is still planned.

Alignment A10 (dev-notes `fde5f80`) and developer facts applied: manifest.json
layout (M1), default init config for the session manager (H1), the manager's
stderr log under `logs/plugins/` (H2), connector stderr (L1), a real backup
overlap with seeded data (S1, `P3_S1_MB`, default 1024), the room's exact update sentence on both attach routes (T1 as revised by A11); the candidate connector built with the `BuildProtocol=2` override is blocked, see below, a
floor raised by create/post/delete of a channel (F1), and the `live.snapshot`
frame with `id: W` and top-level `cursor_reset`/`cursor` (F2, revised 58752ee).

C7 connector sentence (A11 real upgrade path): `TestC7UpgradedRoomRefusesRunningConnector`.
`P3_CANDIDATE_CHECKOUT` is a clean git checkout of the candidate; `teamup
install --from` builds its core with `go build`, inheriting the caller's
environment, so the test passes the override as `GOFLAGS=-ldflags=-X=<pkg>.BuildProtocol=2`.
Source facts: the room compares the bootstrap protocol with
`connectorprotocol.Current()` (the same value the connectors send), and the
installer refuses only while the room is running (`requireQuiescent`). The test
records the room and connector PIDs and executable SHA-256s, and reports a
failed precondition (connector ended by the stop, install refused, room still
expecting protocol 1) as PRECONDITION NOT MET.
