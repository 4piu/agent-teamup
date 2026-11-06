# NEXTMODEL page acceptance

## Changelog

- 2026-11-06: follow design review e1ad9d4: first idle carries the new pair; result completion has no ordering against idle.
- 2026-11-06: wire all three app journeys and audit every post-release idle report; record the five-second normal mail delay.
- 2026-11-06: A-1 journey and affected worker-card coverage, frozen base 34ad0d03.

A-1 runs with a real scratch room, session-manager host, committed Web UI assets,
and each of the fake Claude Code, Codex and OpenCode apps. The scratch operator
holds coordinator permission for commands and browser pairing. A sender session
sends normal addressed mail with the fixture's normal delay of five seconds.
No real model or live room participates.

1. Hold a managed worker's turn and confirm its real report is running/busy.
2. On desktop and phone, open its actions: Change model is offered. Open it and
   read the busy explanation; choose another pair from the host's model list.
3. Submit: the room admits a pending change and the dialog closes before host
   completion. The card says exactly `Model changes to <model> · <effort> after
   this turn` (omit effort segment if null), with no age or generic pending text.
   Its Model fact still displays the old committed pair.
4. Before release, the companion harness reads the native held-turn records:
   the change has created neither another turn nor a landing; the held turn's
   remaining output uses its starting pair.
5. Release the held turn. Observe the first idle report carrying the new committed pair, and the command
   eventually done, without comparing their timing. The waiting line disappears and History says
   Change model · Done. Send one addressed message and verify its native turn
   runs on the new pair.

Browser page-boundary checks in nextmodel.spec.ts cover menu/admission on each
adapter and waiting copy both with and without effort. These use simulated host
responses and do not substitute for A-1. Existing workers.spec.ts,
p6-worker-facts.spec.ts and p6-worker-reports.spec.ts remain regression gates;
their final candidate run is split into isolated shards with separate ports and
outputs. Desktop and phone exploration uses the same final shipping assets.

The browser driver exchanges atomic JSON signals with its companion harness:
ready, submitted (command_id), released (harness), applied, verified (harness),
and done. Any driver error writes failed.json and a screenshot. Companion waits
must also check failed.json and process exit. Traces remain in the evidence
folder. A scratch-only SQLite audit trigger records the reported pair atomically at
the first post-release idle report, so a later heartbeat cannot hide an old pair.
Native records establish the held and following turns' models. Command result
delivery holds nothing and has no timing oracle against idle.

Deadlines: 5 seconds for page observables unless stated otherwise, 35 seconds
for model application (host operation bound is 30 seconds), 60 seconds for
result delivery, 120 seconds for the final native-message verification signal,
and 65 seconds for browser signals. A failed precondition is recorded separately from a
product failure. No unexplained product failure is retried.

Cleanup: stop the scratch browser, launcher, room and host/app process groups;
verify those processes are gone. Retain traces/native records outside the
worktree. Delete only the scratch homes and sessions created by the case.
