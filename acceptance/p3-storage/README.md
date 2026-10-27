# AT-209 / P3 storage and connections acceptance (first source)

Tester-owned. Names, paths, modes, texts and codes come only from contract
section A8 (dev-notes `f0153fa`); cases come from the unchanged independent
list (`logs/P3/cases/P3-case-list.md`). Built at product `15ac914f`.

Coded now (4 of the 17 Ready-requires cases): A1, A7 (room store half), C1, C7.
`catalog_test.go` freezes all 17 and marks the rest planned, not coded. C3/E5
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
