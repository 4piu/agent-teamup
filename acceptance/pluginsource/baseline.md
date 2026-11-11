# PLUGINSOURCE fail-first evidence

Changelog: 2026-11-11 — record main-product failures and the bounded fixture/assertion delta.

Product base: `c7c7fa775504b5037bd302317f236a571dba7550`.
Only tester-owned files differ from that base. Neither run includes product
implementation changes. These are fail-first proofs, not acceptance.

| Run | Test commit | Command | Outcome |
| --- | --- | --- | --- |
| First full assigned cases | `dae91713a403fa9b213e5de366d4f2c6b9cc19ff` | `PLUGINPAGE_SUITE=pluginsource python3 acceptance/pluginpage/run.py` | Five expected failures; desktop and phone I-1: missing `Install a plugin` heading; desktop/phone I-2 and desktop A-1: missing `Choose a file…` control. Phone A-1 intentionally skipped. |
| Bounded changed-case check | `f8080ff2169554cf929e9dc41adacb952c09cb7f` | `PLUGINPAGE_SUITE=pluginsource python3 acceptance/pluginpage/run.py --grep 'I-2\|A-1'` | Three expected failures on the explicit missing-file-control assertion; phone A-1 intentionally skipped. I-1's initial failure is carried from the first run. |

The second command's argument is the regular expression `I-2|A-1` (one
shell-quoted argument). The fixture delta preserves A-1 preconditions before
its product assertions, requires additional recorded worker launches after
replacement, and checks file-control visibility before opening a chooser.
No product oracle was loosened. The complete first run remains unchanged.

Evidence folders, relative to `~/Documents/Project/teamup-work/`:

- `logs/pluginsource/20261111T140548Z/`: first `build.log`, `test.log`,
  `manifest.json`, `input-hashes.json`, source seed toolchain, retained
  screenshots/traces and room cleanup reports.
- `logs/pluginsource/20261111T141215Z/`: changed-case outputs, including
  `rooms/*/A-1-preconditions.json` with two actual managed members, their
  conversation IDs, and two recorded launches each (before and after the
  base-to-candidate core install). The eventual plugin replacement must add
  a new launch for each member while retaining both conversation IDs.

Both manifests report no setup failure, no OOM and successful removal of
the exact container and scratch directory. Peak container memory was
1,741,234,176 and 1,672,863,744 bytes against a 4 GiB limit. Every executed
room cleanup report says stopped, unreachable and scratch removed.

Static checks: all six desktop/phone variants were discovered by Playwright;
Python runner parsing and `git diff --check` passed. No page unit, product Go,
conformance, broad browser or catalog gate was run in this tester authoring
assignment. The final-head I-1/I-2/A-1 verdict belongs to Theo; downstream
assertions beyond the missing controls await that candidate run.

Cleanup: all created rooms, clients, fake native transcripts, containers,
scratch clones/profiles/bundles and the temporary dependency symlink are
removed. The tester branch/worktree is retained for unchanged composition
and review fixes until landing; durable logs are retained until the install
smoke, under Dave's cleanup ownership.
