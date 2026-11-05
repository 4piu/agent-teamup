# PLAINWORDS acceptance

2026-11-05: independent real-server acceptance and contract-aligned regression oracles.

Product: `fbf247512c2846cd8ccff62f72c4543d0d7356ee` (Rex approved).
Tester branch: `test-plainwords`. No product or generated shipping assets changed.
Verdict: **NOT ACCEPTED**. A-1..A-8 expand to 26 desktop/phone checks: 24 pass, two fail for the same A-3 revocation behavior.

## Finding for Uma

A-3/P-2: pair Disposable browser, pair a separate browser named PLAINWORDS administrator, then revoke Disposable browser from the administrator's Access settings. Both desktop 1280x900 and phone 390x844 display:

`This browser is not trusted for this project. Pair it again from the project address.`

Required after revocation:

`This browser is no longer trusted. Pair it again.`

The target is unambiguous (exactly one Revoke Disposable browser button). Real revocation closes the connection; the target's pairing-code request then returns 401 unauthenticated and browser-session:activate returns the same code/text. The denied overlay selects the unauthenticated sentence. Trace, screenshot, error context and recorded response bodies are in `results-final-delta/` and `cases-final-delta/`. No fix attempted.

## Method and provenance

Real candidate core, manager and committed Web UI assets, isolated scratch projects, protocol fixture host; proxy only for explicit refusal/entry faults. A-5 uses the real native HostActor with its fake adapter refusing Clear and restoration, posting the result to the actual scratch core. A-3 expiry uses the exported launcher clock seam; A-6 missing-assets uses an explicit Go overlay with an empty embed.FS. These two scratch variants do not change committed product code/assets. Chromium Playwright image `mcr.microsoft.com/playwright:v1.63.0-noble`, private per-phase HOME/XDG/TMP/output; no live room or port 4179.

Evidence root: `/home/foo/Documents/Project/teamup-work/logs/plainwords-acceptance/`.
`manifest.json` and `case-costs.csv` name the valid source phase and wall/machine hold per case (61.888 case-seconds total, overlapping two workers). Earlier fixture failures and original traces remain separately preserved, and are not product verdicts.

Valid phase selection: A-1 and A-3 revocation final-delta; A-2 double401-valid; A-3 cookie delta; expiry expiry-valid; A-4 initial; A-5 corrected; A-6 wrong Host corrected, missing-assets initial; A-7 initial; A-8 invalid project path corrected, malformed/remembered locator initial.

A-2 initially left the supposedly ended room session alive in the injection fixture; the valid proof explicitly deletes the real session before both injected refusals. Expiry initially used an environment variable stripped by the manager; the valid clock driver derives its path from the real bootstrap project root. Neither setup error is a product failure. All 24 valid passing checks and both revocation failures are fresh at the exact product head.

## Regression evidence

Selected mock browser/storage/retry/member/worker suites: 206 cases, final corrected result 198 pass, eight existing skips. Four isolated shards took 140.006 seconds. Original run had two stale wrong-project diagnostic expectations; contract P-7 requires the new exact sentence. The tester assertion was corrected and only those two viewport cases rerun: 2/2 pass in 1.580 seconds. Original failed results retained.

Real W3/W3b/W6 suites: 100 pass, four opt-in skips in 271.182 seconds. The four replacement/reload cases were then enabled with TEAMUP_W6_S5_READY=1: 4/4 pass in 124.251 seconds. W3-16's prior diagnostic-step oracle was updated to P-4's host-owned sentence exactly once in card and History, with internal codes hidden; the real suite covers it.

Sharded sampling: max load 8.758, minimum available RAM 5,848,797,184 bytes, minimum free disk 12,926,160,896 bytes. No timing failure, retry or flakiness ruling. Native/unit/build/type/asset-identity evidence from Uma/Rex at the product head carries; not rerun here.

## Commands

All exact Docker commands and timestamps: `command-<phase>.json`. `run.py`, `mock-regression.py`, `inputs.json` (binary and asset SHA-256), `assetless-overlay.json`, `assets-missing.go.txt` and phase JSON/logs retained with evidence.

Build at the product head with GOWORK=off CGO_ENABLED=0 GOMAXPROCS=2 TMPDIR=/var/tmp/pw-tess/tmp and -p=2: root ./cmd/teamup, ./cmd/teamup-core and -tags acceptance ./acceptance/followup/fixture-service; Web UI ./cmd/teamup-webui and ./browser-tests/plainwords-clock, plus launcher with the recorded assetless overlay; session-manager `go test -c -tags acceptance ./internal/worker` for the HostActor driver.

Run `python3 <evidence>/run.py <phase> [Playwright arguments]`; PLAINWORDS_CONFIG selects the checked-in real/mock regression configuration. Per-phase command JSON supplies all binary, evidence and output paths. Mock shards use unique TEAMUP_MOCK_PORT values. The acceptance test's afterEach records wall_ms including setup/cleanup.

Cleanup: private containers and child processes ended; disposable scratch/binaries/homes and dependency symlink removed. Tester worktree/branch and evidence retained for Uma's fix and exact-head delta acceptance. Main, developer worktree and live state untouched.
