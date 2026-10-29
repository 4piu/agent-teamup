# AT-208/209 follow-up acceptance (first source)

Tester-owned. Cases come from `implementation/2026-10-28-p2p3-followup-independent-case-list-claude.md`
(notes `5564e47`) and the frozen contract with A1..A9. Product base `745dadf0`.
Harness copied from `acceptance/p3-storage` (env prefix `FU_`: `FU_BINARY`,
`FU_EXPECTED_SHA256`, `FU_CONNECTOR_PROTOCOL`, `FU_SCRATCH`); p3-storage is not
changed and its older oracles (for example C7 "two" refused) stay as written.

`catalog_test.go` maps every case id to its test or marks it planned. This is
source only: it type-checks (`go vet -tags acceptance`), nothing has been built
or run.

Current slice: **S1** (FUC-2, FUC-7, FUC-11). S2..S5 cases already coded stay
as written and are not part of this phase; all other cases are planned in
`catalog_test.go`, never dropped. FUC-11 uses a tester-owned fixture service
(`fixture-service/`, bundle id `fu.changes`) that posts batches when the test
drops a command file. Baseline evidence: `logs/P2P3-followup/S1/manifest.md`.

Smallest fail-first command (needs a grant): one build, one test, 60 s cap:

    FU_BINARY=<core> FU_EXPECTED_SHA256=<sha> FU_SCRATCH=<scratch> \
      go test -tags acceptance -count=1 -timeout 2m -run '^TestFUC3aMinimumProtocolOnEveryRoute$' -v ./acceptance/followup

Expected at the base build: fails on protocol 2 being refused.


S2 FUC-3g launcher slice uses the same real-room fixture with an externally
pinned Web UI executable; it starts no browser/frontend. Build that executable
from the product head with minimum 2, using the single
`launcherMinimumLinkerSymbol` constant in `launcher_test.go`, then set
`FU_WEBUI_BINARY` and `FU_WEBUI_EXPECTED_SHA256` alongside the existing exact
core inputs. Run only `TestFUC3gLauncherRefusesOlderRoomWithoutRetry` (90 s
passing-path budget; no retry). The transparent recording proxy forwards the
real core responses; it observes bootstrap/DELETE while the actor makes real
paired/activated launcher requests. The final oracle checks 409/code/exact
sentence, exact closed-handle 401 and 60 s without a second bootstrap. The
first wrong response stops immediately, preserving baseline failure.

## P4a-2 connector slice run

`p4a2_connector_test.go` (tags `acceptance p4a2seam`) and `p4a2_wire_test.go`
(tag `acceptance`). The slice cases together take 10 to 15 minutes, more than
`go test`'s default 10 minute timeout, so the package always gets an explicit
budget, and C-33 (about 3.5 min, 10 000 sends) runs on its own:

    FU_BINARY=<core> FU_EXPECTED_SHA256=<sha> FU_SCRATCH=<scratch> \
      go test -tags 'acceptance p4a2seam' -count=1 -timeout 45m \
        -run '^TestP4a2' -skip '^TestP4a2C33Holiday$' -v ./acceptance/followup
    FU_BINARY=<core> FU_EXPECTED_SHA256=<sha> FU_SCRATCH=<scratch> \
      go test -tags 'acceptance p4a2seam' -count=1 -timeout 10m \
        -run '^TestP4a2C33Holiday$' -v ./acceptance/followup

Evidence: C-22 (and P4a C-24f) keep their VACUUM INTO copy and SQL proof in
`$FU_EVIDENCE_DIR/<test>/`, by default `<scratch>/evidence/<test>/`, also
after a pass. Remove that folder with the run's other evidence when the run's
record is closed.
