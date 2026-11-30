# AT-353 attachment chip browser cases

## Changelog

- 2026-11-29: Alice ruled B-2 concerns painted frames; replace pre-RO rAF sampling with a later-created ResizeObserver, keep equal size and tighten W tolerance to 0.5px. Original 698d208d results retained as pre-RO method evidence.

- 2026-11-30: AT-384 raises the composer's wrapping attachment scrollport cap from 8rem to 10rem; the no-clipping and no-horizontal-overflow oracles stay unchanged.
- 2026-11-29: inspect the actual composer scrollport (grid or wrapper); candidate 5a52225b moves scrolling to a wrapper.

- 2026-11-29: B-1/B-2/B-3 from frozen spec, including Alice's f5fe2cb minimum-width ruling.

B-1: In both the composer and a received message, use one short file, one long file, three mixed files (including an image), and eight mixed files. At 1440, 900 and 390 px in light/dark, measure equal width/height within 0.5px, width from full-name measurement and the available row/gap/12rem formula, wrapping and left-aligned last rows, preserved full-name tooltip and truncated extension, short name fully visible, no horizontal overflow, and the composer's 10rem scroll cap.

B-2: Drag the real Members panel separator through 24 pointer steps with three mixed files in the conversation. Record every resize delivery after the page observer, before paint; require changing conversation widths, equal chip width/height and W following that frame's available row width, then check the final layout. Both themes.

B-3: Composer and conversation bounds and WCAG scans at all three widths in both themes. At final acceptance also select attachments.spec.ts, at339-attachment-name.spec.ts and message-composer-polish.spec.ts for existing affected-screen coverage. Run each spec separately; no full suite.

Existing-oracle audit: browser-tests searched for attachment width, ellipsis, 15rem/20rem, fixed 240/320 widths and phone grids. The only dedicated attachment width oracle is at339-attachment-name.spec.ts; its contract remains full natural name when it fits, so it is retained unchanged. No old fixed-width/grid assertion was found to replace. The new cases permanently assert one size per set and the new width formula.

Execution: tester-only overlay on assigned main 723e7941f. Fail-before runs only after Dave releases the browser lane, load <8 and >=4GB available RAM. First failures retained; candidate acceptance is a separate exact-head run with committed shipping assets. Evidence: teamup-work/logs/at353/tess/. Cleanup: owned temporary dependencies/output/processes removed after evidence preservation; branch/worktree kept for composition and acceptance.
