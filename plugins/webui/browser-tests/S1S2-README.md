# S-1 / S-2 browser cases

Changelog: 2026-11-29 — AT-337 updates SH-4 for the single resting panel border, the full-panel-height hover/keyboard line with an unchanged hit area, and the uncapped conversation content width.

Authority: `dev-notes/implementation/2026-10-30-webui-shell-landmarks-search-bound-contract-claude.md`, including Alice's `a67e5f2` correction (2026-10-30). Product base: `057c49558ef11e835a6d5eff0ec115af0585489e`.

- SH-1 / S1-1: whole-page axe with exactly `region` and `aria-allowed-role`, desktop with both panels, phone with each drawer open.
- SH-2 / S1-2: desktop accessible named landmarks contain their lists and both resizer separators; role lookup reads the accessibility semantics of `display: contents` directly.
- SH-3 / S1-3: both390px dialogs are panel DIVs with the exact ids and modal attribute; neither closed panel retains a role.
- SH-4 / S1-4: at1280x800 in light theme, the three desktop panels meet with no gutter, have one 1 px `--border` divider at each shared edge, and together fill the viewport. The resizer draws nothing at rest; its hover and keyboard-focus line is 3 px `--primary`, spans from the panels' top (never the banner) to their bottom, and cannot expand the unchanged 24 px hit area. At 1440, with Channels at 160 px and the roster at its derived 288 px minimum, messages and composer content fill the conversation panel without overflow or a second width cap.
- SB-1 / S2-1: send a unique message in the loaded browser, wait for its live article, then search without reload; the real first response and first visible result must be that accepted message.
- SB-2 / S2-2: a different model-free member sends a real explicit mention after load; wait for live display, then open Mentions and For you; the new message must be first in both response and UI. Existing explicit live-head callers may already pass at base, per Alice's ruling; no failing path is fabricated.

Every case owns an isolated real room through the maintained `W6RealRoom`; no mock response or native/model app is used. Both Chromium projects run through `playwright.s1s2.config.ts`. SH-2/SH-4 are desktop oracles and SH-3 is phone-only, so12 collected keys include3 explicit viewport exclusions. Existing shell, panel geometry, drawer, focus and Add-dialog geometry cases stay unchanged and remain required in candidate acceptance.

Before launch provision four private inputs: `TEAMUP_W6_SCRATCH_ROOT`, `TEAMUP_W6_MANAGER_BIN`, `TEAMUP_W6_CORE_BIN`, `TEAMUP_W6_WEBUI_BIN`. Create `TEAMUP_W6_EVIDENCE_ROOT` first (its child creation is not recursive). Set `TEAMUP_W6_PRODUCT_PLUGIN_ROOT` to the exact candidate plugin and `TEAMUP_W6_PRODUCT_HEAD` to the exact product head. Build manager/core from the candidate root and Web UI from its module, without rebuilding shipping frontend assets. Use private HOME/TMPDIR/GOTMPDIR, a short disk-backed scratch root, scrub inherited TEAMUP/OPENCODE/CLAUDE_CODE variables first, and set `PLAYWRIGHT_BROWSERS_PATH=/home/foo/.cache/ms-playwright` after checking the existing Chromium executable. No installation is needed.

Run from `plugins/webui`:

```
./node_modules/.bin/playwright test --config browser-tests/playwright.s1s2.config.ts --workers=1 --retries=0 --reporter=line,json --output <owned evidence directory>
```

The fixture closes its peer session, Web UI and core and removes each private room, preserving external setup/cleanup evidence. The runner owns its copied binaries, home/build/temp roots and dependency symlink cleanup. First setup failures and first case results stay in `teamup-work/logs/S1S2/tester-fail-first/`; no case assertion was loosened.
