# KEEPFOCUS tester cases

Changelog: 2026-11-05 — check the contract label as the accessible name (the existing button is icon-only); real-server desktop/320×568 Enter/wheel cases and frozen-base fail-first.

A-1 seeds 35 messages through the real API using model-free human/peer sessions; pairs the browser to the maintained launcher; scrolls up with the wheel; uses native Tab into Jump to latest; presses Enter or wheels to bottom. The same button must keep focus and label, then disappear only after Tab moves focus to its following visible control. Existing keyboard and regression files are unchanged.

Frozen base f06a9c03a76f1472b2e22f5aa8f5c77da051a109: all four arms fail at the post-bottom toBeFocused assertion (the button is gone), after the native-Tab focus precondition succeeds. Evidence logs/keepfocus-acceptance/base-fixed-setup contains three completed failures; its fourth arm was interrupted at the RAM floor. base-phone-wheel proves that interrupted arm separately (12.002 seconds). The earlier base setup failure is preserved: ordinary predecessor focus scrolled the pane too early; preventScroll corrects only setup. Resource-aborted evidence is not acceptance.

Run from tester checkout; build teamup, teamup-core and teamup-webui from the exact product candidate with committed shipping assets:

```sh
python3 plugins/webui/browser-tests/run-keepfocus.py --head <full-sha> --binaries <three-binary-directory> --scratch <fresh-short-private-directory> --evidence <private-evidence-directory> --node-modules /home/foo/Documents/Project/agent-teamup/plugins/webui/node_modules
```

Pinned Playwright 1.63.0 image; one worker; no retries; private homes/rooms/output; watched resource floors. --grep and --project permit bounded deltas. A-1 independent acceptance and unchanged A-2 serial/sharded proof await the final reviewed head. The afterEach event attachment was added after the first three fail-first arms; it changes diagnostics only. The label assertion uses the exact accessible name, since IconButton has no visible text when the count is zero. This changes only the label-check method after the original failing-focus assertion; all four base failures carry.

Cleanup: owned base rooms, launchers and containers stopped; private scratch and binary inputs removed; tester branch and evidence retained for candidate acceptance. No product or live changes.
