# AT219-01: room settings drive the attachment hints

Stage: `slice`. Assignment msg_2sfvq1ey1qjp36ye5yq5n58bnr, Jira AT-219 (High, missed-by-tests). Product fail-first base210d745e; only tester code is changed. Run the committed shipping assets on an actual server with the Web UI plugin at desktop and390px. W-6 acceptance preempts this work.

Actor: freshly paired real browser in a disposable room. Set max_attachment_bytes4096 and max_message_attachments3 through the CLI; restart, then read the current /v1/config entries with a real operator and require both running values. These are fixture preconditions, not defaults inferred from source. Pair the browser, require snapshot200 and a rendered attachment picker.

Oracle: within5s, Attach files has the existing exact hint `Attach files · 4 KB each · up to 3`; hover shows the same size/count. No Couldn't check file limits error remains. This tests displayed room settings without prescribing the implementation's replacement route. No upload/model is needed.

Evidence: exact tester/product heads and binary hashes, current settings revision/running values, page hint, real browser API statuses, retired /project/limits response body when requested, trace/video/error context on first failure, protected source user-file before/after fingerprints and owned-room cleanup. A failed settings/bootstrap/snapshot precondition is setup failure and does not prove AT-219. A retired-route error plus absent/wrong hint after those preconditions is the intended product RED. No retry.

Harness reuse: w6-real-fixture.ts is copied unchanged from tester9974f463 (real server, exact external binaries, actual pairing, scratch-only profiles and cleanup); auth-helpers.ts already exists at210d745e. No mock server or product code is added. Environment names retain TEAMUP_W6_* for compatibility with that shared harness; writable directories are under scratch/P7/AT219/. Baseline manager/core/Web UI binaries must all come from exact210d745e and committed assets, without frontend rebuild.

Authoring checks: git diff --check only. No build, Playwright collection or browser run yet. Slot request is required before browser execution. This file is a case definition, not a fail-first verdict.
