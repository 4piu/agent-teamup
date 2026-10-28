# AT-208/209 follow-up acceptance (first source)

Tester-owned. Cases come from `implementation/2026-10-28-p2p3-followup-independent-case-list-claude.md`
(notes `5564e47`) and the frozen contract with A1..A9. Product base `745dadf0`.
Harness copied from `acceptance/p3-storage` (env prefix `FU_`: `FU_BINARY`,
`FU_EXPECTED_SHA256`, `FU_CONNECTOR_PROTOCOL`, `FU_SCRATCH`); p3-storage is not
changed and its older oracles (for example C7 "two" refused) stay as written.

`catalog_test.go` maps every case id to its test or marks it planned. This is
source only: it type-checks (`go vet -tags acceptance`), nothing has been built
or run.

Smallest fail-first command (needs a grant): one build, one test, 60 s cap:

    FU_BINARY=<core> FU_EXPECTED_SHA256=<sha> FU_SCRATCH=<scratch> \
      go test -tags acceptance -count=1 -timeout 2m -run '^TestFUC3aMinimumProtocolOnEveryRoute$' -v ./acceptance/followup

Expected at the base build: fails on protocol 2 being refused.
