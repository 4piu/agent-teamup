# AUTORESUME A-8: real page and CLI

Changelog: 2026-11-05 — empty CLI cell means blank, per Bob's handoff; parse fixed columns so blank middle cells cannot shift.
2026-11-05 — tester-first A-8, using Theo's fixture c314c0ea unchanged.

TestAutoresumeA8PageAndCLILimits starts the real core and session-manager in a disposable short scratch root. A8Frames takes one actual free turn with Theo's records/ratelimit-events.json (five_hour .06 and seven_day .17, resets two hours/26 hours ahead). After the native result record and idle, the file is removed and A8Unreported takes a free turn without it. No worker reports, API responses or page data are fabricated.

CLI: actual `chat members` LIMITS column contains `5h 6% resets in ...` and weekly 17% for A8Frames. A8Unreported has a blank limits cell. The LIMITS column is sliced between its header and BRANCH, retaining empty middle cells.

Page: real installed Web UI and committed assets, actual terminal-code pairing, desktop 1280×900 and phone 320×568. The phone context reuses the trusted browser's storage because pairing rotates the code. Real member cards show five-hour/weekly meters at 6/17%, reset text, and the exact full-time title for each reset. Without frames the card shows Limits / not reported by Claude Code and no limit meter. Failures retain project/member/locator and actual card text in the runner log.

Invocation from the candidate tree (private candidate core and short disk-backed scratch):

```sh
FU_BINARY=/absolute/candidate/teamup-core FU_EXPECTED_SHA256=<sha256> FU_SCRATCH=/var/tmp/owned-a8/rooms A8_PLAYWRIGHT=/absolute/maintained/node_modules/@playwright/test/index.mjs PLAYWRIGHT_BROWSERS_PATH=/absolute/playwright-cache GOMAXPROCS=2 GOFLAGS=-p=2 GOTMPDIR=/var/tmp/owned-a8/tmp go test -tags 'acceptance p6one' -count=1 -timeout 10m -v -run '^TestAutoresumeA8PageAndCLILimits$' ./acceptance/followup
```

The harness builds the host/launcher from the candidate tree and embeds its committed shipping assets; it never rebuilds the frontend. Check load<12, RAM>=4 GB and disk>=5 GB first. The case has no retries. Logs/AUTORESUME-page records exact command, commit, core/asset hashes, native records, wall cost and resources. Developer integration places these tester commits first, preserving Theo's shared fake byte-for-byte.
