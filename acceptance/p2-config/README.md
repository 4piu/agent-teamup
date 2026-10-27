# AT-208 / P2 configuration acceptance

Tester-owned source from the independent A-K use-case list, with only route
and field names aligned to accepted amendment A1 at dev-notes commit
`3e2b7800fab99c7fd6ac21ea407e680f15195c29`.

The executable fail-first is `TestC1StartsWithOnlySettingsFile`. It invokes an
exact `teamup-core` build directly, removes the predecessor `config.json`,
creates only `.teamup/config/settings.json`, starts a real disposable room, and
requires `teamup config show`. This deliberately does not install or invoke the
P1 entry, so baseline failure identifies absent P2 configuration behavior.

Proposed bounded fail-first run (requires a separate heavy-slot grant):

```sh
mkdir -p /home/foo/Documents/Project/teamup-work/scratch/P2/build
go build -o /home/foo/Documents/Project/teamup-work/scratch/P2/build/baseline-teamup-core ./cmd/teamup-core
P2_BINARY=/home/foo/Documents/Project/teamup-work/scratch/P2/build/baseline-teamup-core \
P2_EXPECTED_SHA256=4a8ba53b702ae1f1c246d40c000f8b08cb3b8a4d49e5e579035285ecdcbc6d77 \
P2_SCRATCH=/home/foo/Documents/Project/teamup-work/scratch/P2 \
go test -tags acceptance -count=1 -run '^TestC1StartsWithOnlySettingsFile$' -v ./acceptance/p2-config
```

Expected unchanged-baseline result: the real server starts from defaults, then
the direct core refuses or lacks `config show`. The first product assertion is
therefore the missing P2 command/folder contract, not P1 installation.
Before starting the room, the harness uses the baseline core installer directly
to select `P2_BINARY`, verifies the project-local bytes and toolchain record,
and compares its `version --json` identity with the source artifact. It does not
invoke the P1 entry manager.

`catalog_test.go` freezes the complete execution catalog:

- A → C-2; B → C-3/C-4/C-5 plus LOAD-1; C → C-6 plus LOAD-1;
- D → C-7/C-8 plus LOAD-1; E → C-9; F → C-3/C-6/C-10/C-11/C-13 plus LOAD-1;
- G → C-11; H → C-13; I → C-1/C-12/C-15; J → C-4/C-6/C-9/C-15 plus LOAD-1;
- K → C-16 at release acceptance; contract-only display/avatar coverage → C-14.

Every action has a 10-second deadline and stops at the first wrong observable.
Each case uses a fresh folder beneath `teamup-work/scratch/P2`. Intended
scratch actors are the owner, a second stale writer, a scripted idle/offline
consumer, and a scripted session manager. These are protocol stand-ins only:
no native application, credential, model call, or live-room state is used.

Source-only exclusions for this packet: no real-server/fail-first execution,
no acceptance verdict, no race/crash/offline run, no P8 migration, no browser,
no native/model call, and no broad suite. C-16 and LOAD-1 stay release-stage;
they are not silently narrowed or counted as passing.
