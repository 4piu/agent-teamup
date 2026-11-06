# Sharded browser runner

Changelog: 2026-11-06 — retain the previously used four-shard runner and require browser-container memory margin (AT-296).

Run `node browser-tests/run-browser-shards.mjs browser` from `plugins/webui` in a fresh, capped cgroup v2 browser container. The default is four shards, each with one configured browser worker, isolated ports, homes and artifacts. `TEAMUP_BROWSER_SHARDS` selects 1–16 shards. The runner retains blob reports, merged HTML/JSON and `test-results/merged/manifest.json`. Its source before the AT-296 memory addition is the previously used tester runner at `788796cc3e124e77191331244cbd3ad27f0af22e`.

Every run reads `memory.max`, `memory.peak` and `memory.events` before cases and after report merging/child cleanup. All browser descendants must share that container's cgroup. Use a fresh container because the kernel peak is cumulative; an earlier high peak conservatively rejects the run. The manifest and terminal summary report cap bytes, peak bytes, OOM-kill delta and remaining margin. A peak at or above 85% of the cap, any new OOM kill, changed cap/reset counters, or unavailable metrics sets `status: "setup-failure"`, `verdict: null` and exit code 2. Case results remain available as observations. Other failed runs exit 1; a passing run with margin exits 0. The runner never retries cases or raises the cap itself.

The existing host resource floors still apply: load below 12, at least 4 GB available RAM and 5 GB free disk. A host launch wrapper must continue checking those floors during a long run. For AT-296 keep four workers and the original 8 GiB cap first; only a setup failure for missing margin permits a separately recorded larger cap within those floors.

Axe calls retain their original rules, tags, scopes and assertions and request detailed violations only. The reaction-error contrast audit in `reactions.spec.ts` also retains detailed `incomplete` results because it asserts that axe evaluated the text and buttons. No case consumes passes. Unrequested result categories may retain axe's rule summaries and one representative node; `resultTypes` controls node detail, not rule selection.
