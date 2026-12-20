# Sharded browser runner

Changelog: 2026-12-19 — default-sans: each shard also maps the default sans face (what system-ui and an unnamed sans-serif ask for) to Inter, then Liberation Sans; the container default, WenQuanYi Zen Hei, has no bold. The font proof checks that system-ui and sans-serif at weight 700 render Inter-Bold or LiberationSans-Bold. 2026-12-03 — system-font: each shard maps system-ui and ui-sans-serif to the pinned Inter faces with a local fontconfig alias. The Chromium proof checks the declared page system stack and verifies the exact rendered Inter faces at 400, 600 and 700. The manifest records both. 2026-12-01 — history-focus: document the dedicated WebKit screen and the changes that require it. 2026-11-20 — FONTFACE: the container renders the page in Inter (`fonts/inter/`, SHA-256-checked into the run's data home by the launcher; a mismatch is a setup failure before any case) and shard 1 records the rendered font at weights 400, 600 and 700 in `manifest.json` (`fontProof`), failing the run if it is not Inter; `TEAMUP_FONT_SOURCE` points the launcher at another font folder for the planted-checksum case only. 2026-11-06 — default to the accepted two-shard, 10 GiB combination; place axe resultTypes options before rule/tag selection (the installed API replaces options); join PID/start-time-checked host preparation descendants before scratch cleanup; commit the launch/build/setup paths, add the memory gate and result-detail selection; restore SHARDS as in-flight work.

Run `npm run test:browser` or `npm run test:browser:catalog` from `plugins/webui`. Prerequisites are Node/npm dependencies from the lockfile, Python 3, Go, Docker and the locally available `mcr.microsoft.com/playwright:v<installed-playwright-version>-noble` image. The launcher records and runs the resolved image ID. All browser engines use that image, including WebKit. No source overlay is required.

The default is two shards, each with one browser worker, isolated ports, homes and artifacts. `TEAMUP_BROWSER_SHARDS` selects 1–16 shards. `TEAMUP_MOCK_PORT` optionally sets the first consecutive port; otherwise each port is selected at launch, excluding 4179. Extra file/grep/project filters pass through. The browser command builds the exact checkout's real-room and Plainwords fixture binaries once, then runs the default shards and, after they finish, SCALEDISK's three desktop cases once under its own config. A phone-only selection excludes that sidecar. The catalog command retains the committed screenshot oracle and catalog config. Each shard's catalog outputs are private.

`run-browser-container.mjs` creates one fresh capped container for the run (4 CPUs, 10 GiB RAM and 1 GiB shared memory), supplies private umask-077 fixture paths, and removes the owned container and short scratch tree at completion. `TEAMUP_BROWSER_MEMORY` selects a different Docker memory limit explicitly; it is never increased automatically. All launch/build source lives here. Standard dependencies, caches and the browser image provide tools, not test-source overlays. `run-browser-shards.mjs` is the inner runner and requires these container/fixture inputs; npm invokes it through the launcher.

The runner retains per-shard blob reports, merged HTML/JSON and `test-results/merged/manifest.json`. `container-run.json`, `input-hashes.json` and `build.log` retain host launch/resources and build provenance. Before another run in the same checkout, retain the preceding evidence elsewhere. A full browser run currently collects 2,044 default keys plus three SCALEDISK keys; catalog collects 164. Historical spec counts describe its earlier base.

Every run reads `memory.max`, `memory.peak` and `memory.events` before cases and after merging/child cleanup. All browser descendants share the container's cgroup v2. A fresh container avoids lifetime-peak contamination. The manifest and terminal summary report cap bytes, peak bytes, start/end OOM kills, delta and remaining margin. A peak at or above 85% of the cap, any new OOM kill, changed cap/reset counters, or unavailable metrics sets `status: "setup-failure"`, `verdict: null` and exit code 2. Case results remain observations. Other failed runs exit 1; a passing run with margin exits 0. No case is retried automatically.

The host launcher checks load below 12, at least 4 GB available RAM and 5 GB free disk before starting, waits with 30-second resource rechecks, then monitors every five seconds throughout build/run. A failed floor stops the owned run and records a setup failure. The memory-margin rule permits an explicit lower shard count or different cap to meet the margin, preserving all cases, audit scope and assertions. Record method, cap, peak and wall time; a setup failure is not a verdict or acceptance round.

Axe calls retain their original rules, tags, scopes and assertions and request detailed violations only. The reaction-error contrast audit in `reactions.spec.ts` also retains detailed `incomplete` results because it asserts that axe evaluated the text and buttons. No case consumes passes. Unrequested categories retain rule summaries and one representative node. In the installed axe pair, `resultTypes` reduces final report detail; it does not reduce raw `runPartial` serialization, transport or helper parsing. No memory-saving claim follows from this option alone.

Run `node browser-tests/check-axe-options.mjs <baseline-head> [candidate-head]` to compare all current62 audit builder configurations with a recorded baseline using the installed AxeBuilder, without a browser. It requires the baseline in local Git history and verifies runOnly/scopes as well as allowed result detail. Missing lexical variable values use identical sentinel inputs in both configurations; original expressions are otherwise unchanged.

## history-focus WebKit screen list

The dedicated `history-focus-webkit` suite exercises the conversation scroller's native Tab to Load older at 1440 and 390 px. The regular browser suite and the install full run use their existing screen lists. The unit enumeration covers event ordering on every page change.

Run one batch of 100 attempts per project before landing a change that affects any of the following. Judge the effect across the change, including shared code and dependencies.

- Conversation scroller pins, anchors, or placement (`conversation-scroll.ts`).
- Virtual list setup, rendered range, measurement, or TanStack version.
- Focus keeper behavior or any page focus into the scroller.
- Scroller layout, including its box, paging controls, and unread bar.
- Playwright or WebKit version.

From `plugins/webui`, run:

```sh
TEAMUP_BROWSER_MEMORY=6g TEAMUP_BROWSER_SHARDS=2 node browser-tests/run-browser-container.mjs history-focus-webkit --repeat-each=100 --retries=0
```
