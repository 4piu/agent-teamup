# PLUGINSOURCE acceptance cases

Changelog: 2026-11-11 — I-1 proves a restart by a second launch context entry in the service ledger, not a new service ID (stable across launches); I-1 writes the service config and restarts the room before the page opens; the plugin row is found by plugin ID. 2026-11-11 — preserve A-1 preconditions and require fresh worker launches after replacement; bound missing-file-control assertions. I-1, I-2 and A-1 authored against the frozen AT-307 contract at c7c7fa77.

Run from the checkout root:

```sh
PLUGINPAGE_SUITE=pluginsource python3 acceptance/pluginpage/run.py
```

The maintained PLUGINPAGE/W-6 harness supplies scratch rooms, real manager,
core and Web UI proxy, isolated profiles, terminal pairing, a model-free
Claude worker and teardown. This suite adds an HTTPS source with a private
CA passed through `TEAMUP_ENABLE_TEST_COMMANDS=1` and
`TEAMUP_TEST_PACKAGE_CA`. Every case owns its ports, room, files and output;
desktop and phone run with two workers and zero retries. No owner app,
credential, live room or real model is used. Committed shipping page assets
are embedded in the tested Web UI; this runner does not regenerate them.

| Case | Coverage and oracle |
| --- | --- |
| I-1, desktop and phone | PS-1–4, PS-7–8: real HTTPS redirect from 127.0.0.1 to 127.0.0.2; dialog source, final serving host, plugin ID, effect and fingerprint from external `sha256sum`; staging selects nothing. Hold the outgoing install request to observe the exact pending text within one second. Install the shared P2 service fixture, then upload its newer bundle. Assert selected and running versions, enabled state, a second launch context entry in its ledger (the service ID is stable across launches), CLI source text, upload origin and digest in the toolchain. Phone controls are at least 44 pixels high and the page does not overflow. |
| I-2, desktop and phone | PS-1, PS-3, PS-7–8: upload a valid core archive and assert the plugin-package refusal; reject an http address without a staging request. Cancel a valid package, observe DELETE 204, an empty staging folder and no selected plugin. Stage again, stop/start the real room, verify its folder is empty and confirm the old dialog: the missing-package text is shown and nothing is selected. |
| A-1, desktop | PS-1–4, PS-8 and PL-8: create the source seed from exact base c7c7fa77, use the base manager and core, create two model-free managed workers and record their native conversation IDs. Stop the scratch room/client, replace the manager executable and install the candidate core and shipping Web UI, preserving the source-installed base Managed agents. Show the uploaded candidate Managed agents package with its fingerprint and worker impact lines; Replace selects and runs 0.2.0 and both workers return with exactly the original conversation IDs. |

For A-1 the candidate session-manager executable is packaged with an explicit
0.2.0 manifest version to distinguish the running selection from base
0.1.0-dev. The HTTPS and upload packages contain the existing P2 service
fixture executable with 1.0.0 and 1.1.0 manifests. The service's own ledger
proves restart rather than relying on a selected-version label alone.

The runner records the tested commit, base seed commit, input hashes, complete
commands, resource samples, Playwright failures/screenshots/traces and
per-room cleanup under `teamup-work/logs/pluginsource/`. Setup failures are
distinct from product assertion failures. The final candidate run belongs
to Theo; this tester branch supplies the fail-first cases only. Broad browser
and screenshot catalog runs remain separate assigned gates.

Cleanup: the runner stops and removes its exact container and scratch root;
the shared fixture stops its own client and room. Evidence and this tester
worktree remain for composition/review until landing and the install smoke,
as assigned by the delivery PM.
