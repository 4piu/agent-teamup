# AT-366 browser acceptance cases

Base: main172219eac16c26592ef21f81c18e55dc14bccf5b. Current spec: dev-notes/implementation/2026-11-29-at366-attachment-list-claude.md, Alice notes62ea916. The room offset route is already landed. Tester owns browser cases and methods; product work belongs to Uma on at366-page.

## B-1 — AL-1: activate only files the route serves inline

Use a real isolated room/server with130 attachments, including an image, text/plain, application/octet-stream names ending.log and.txt, PDF, zip, audio and video. Keep popup and download event records for each action. Exercise pointer activation and keyboard Enter separately.

- Image row opens the image viewer with the selected image and starts no download. Close it through the normal control.
- Plain text and.log/.txt rows each open a new tab showing the served text; no download starts. Verify the text body and close only tabs created by this case.
- PDF, zip, audio and video rows do nothing when their non-button row content is clicked or receives Enter: no popup, navigation, image viewer or download; rows have no link semantics, no activation tab stop and no pointer cursor. Inspect row content separately from its explicit download and other action buttons. A PDF row is inert under the amended spec; never expect it to open a viewer/tab.
- The explicit Download button for each type still downloads the named file. Verify one download per activation and retain its filename evidence.
- All activation uses the existing file URL. No Blob fetching or replacement route is part of the fixture or expected product.

## B-2 — AL-2, AL-4, AL-5: page size, jump and changes underneath

Seed130 deterministically ordered files. Default50 shows1–50. Choose25; verify25rows and page1, preserving search and sort. Jump to4 by Enter: rows76–100. Next shows101–125; Previous returns76–100 unchanged. Type99 and commit: clamp to last page6 and show126–130. Invalid non-number entry restores the current page; use actual keyboard input and blur/Enter, without setting React state or a synthetic number value. Exercise committing a valid jump by blur too. Reload:25 remains selected in this browser. Choose100: reset to page1, show1–100. Changing size retains filter and sort.

For a jumped page, inspect real attachment-list requests: offset=(n-1)*size; Previous/Next continue from the shown page with the route's cursors. Add/remove files while the list is open: re-read the shown page, update count/M, and after removing the last page's remaining files step to the new last page with coherent rows. Do not substitute a mock-only proof for this real-server case.

## B-3 — affected screens, layout bounds and accessibility

Existing Settings Attachments list cases: room paging/sort/search/totals/jump-to-message, stale sort response and removal coherence; channel Attachments list wherever it shares the changed pager; real-room PAGEPOLISH T-7 room/channel cases. Retain AT-365's sticky header/divider/sort-radio/icon-button assertions. Update only assertions made stale by the page-size/jump layout in this batch.

At1440 and390, light/dark: pager controls stay within the panel with layout bounds and WCAG accessibility scan. Files per page has choices25/50/100; Page number has its specified accessible name. At390 (<=640), size starts the pager line and range text is hidden; desktop shows the range and end-aligned pager. Previous/Next names, disabled states, field labels and keyboard ordering remain checked. Include exploratory keyboard/pointer/touch use of the list and pager; no catalog gate.

## Execution and predicted fail-before

Executable cases live in at366-attachment-list.real.spec.ts. Empty-room and no-match searches must hide the entire pager at desktop and phone widths. Before candidate acceptance, run new cases on committed main assets and preserve first failures: current main activates PDF/zip/audio/video rows and lacks Files per page/Page number. These are predictions, not executed verdicts. Acceptance uses an exact reviewed merge-ready product with tester commits first and committed shipping assets; record range-diff, exact heads and commands. AT-345 is blocked; Dave authorized AT-366 now. AT-370 belongs to Wanda. Start browser runs only under the current room load/isolation rules (load<8, RAM>=4GB); no browser run is started for this case-list checkpoint.

Cleanup: assigned test-at366 branch/worktree retained for executable cases and acceptance. No temporary process or fixture room created. Evidence will be retained through install smoke.
