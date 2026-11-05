# PLAINWORDS revised A-3 tester handoff

2026-11-05: Alice's bc8bcbd ruling corrects the external-revoke oracle and adds self-revoke; held-successful-receipt order exposed by Rex is a real browser regression case.

A-3 cookie-removal and expiry proofs carry unchanged. External revoke now requires `This browser is not trusted for this project. Pair it again from the project address.` The new self-revoke case opens Settings → Access in the current browser and confirms its own revoke. A Playwright fault proxy forwards that request to the real launcher, verifies a real200 receipt with state=revoked, holds delivery, waits for the actual stream/activation denial overlay, then releases the receipt. The final overlay must say `This browser is no longer trusted. Pair it again.` and retain Open project address. No mocked success or new revocation signal.

Fail-first: reviewed productfbf247512c2846cd8ccff62f72c4543d0d7356ee, unchanged product/shipping assets relative to rebased2ba96acb. Desktop+phone both fail only the final self-revoke sentence, after actual401 unauthenticated probes and a delivered200 receipt. Command/rawJSON/trace/case-cost records: `/home/foo/Documents/Project/teamup-work/logs/plainwords-acceptance/a3-delta/fail-proof/`. Two cases,10.002s Docker wall, no retries. Earlier fail-first phase had only a missing evidence-parent setup error; preserved separately. Runner now creates that parent.

Run the checked-in tester case/config unchanged from this tester worktree. The candidate's Web UI executable must embed its committed rebuilt shipping assets; do not rebuild the tester branch's old assets for a fixed-head proof. The runner mounts this tester worktree read-only and mounts product executables from the supplied private directory. It neither edits nor cherry-picks into the developer worktree.

Build four static inputs from the candidate, under the developer's own short temp/build root, with GOWORK=off CGO_ENABLED=0 GOMAXPROCS=2 and -p=2:

- root: `go build -p=2 -o <inputs>/teamup ./cmd/teamup`
- root: `go build -p=2 -o <inputs>/teamup-core ./cmd/teamup-core`
- root: `go build -p=2 -tags acceptance -o <inputs>/teamup-fu-fixture-service ./acceptance/followup/fixture-service`
- plugins/webui: `go build -p=2 -o <inputs>/teamup-webui ./cmd/teamup-webui`

Exact bounded invocation (replace only the developer-owned inputs/head/scratch/evidence paths):

```sh
python3 /home/foo/Documents/Project/teamup-work/worktrees/test-plainwords/plugins/webui/browser-tests/run-plainwords-a3.py \
  --head <exact-candidate-full-sha> \
  --binaries <inputs-containing-the-four-binaries-above> \
  --scratch <new-private-short-scratch-path> \
  --evidence <private-evidence-path> \
  --node-modules /home/foo/Documents/Project/agent-teamup/plugins/webui/node_modules
```

Default grep runs ONLY the external and held-receipt self-revoke arms, desktop1280x900/phone390x844: four cases. `--grep 'A-3 self-revoke'` runs only the newly failing pair for developer fix proof. The runner requires a new scratch path, uses a private HOME/XDG/temp/room/output for the run, pinned Playwrightv1.63.0-noble on host network,2workers/retries0, and stops its own container if load>=12/RAM<4GB/disk<5GB. No mock4179, models or live room. Exact Docker argv, binary hashes, resource samples, wall time, per-case wall_ms, first failure traces and outputs remain under evidence.

This is the fail-first handoff. Fixed-head developer proof, focused Rex review and Tess independent four-case delta acceptance remain separate. No fixed-head acceptance is claimed.

Cleanup: fail-first containers and scratch-room processes ended; private build inputs and fixture scratch retained only through handoff, then removed by Tess. Committed tester worktree/branch and evidence retained. Developer/main/live untouched.
