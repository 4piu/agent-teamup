# AT-364 acceptance cases

Base main dde18e26a69128f4b0e3b74075402db654f6cc2d. Frozen contract: dev-notes/implementation/2026-11-29-at364-motion-claude.md (MO-1..MO-6). Browser tests own method; Alice owns durations and geometry. Product implementation is Ivan's.

## B-1: mirrored motion, final placement and stable neighbours

At 1440 and 390, choose Normal through Settings Appearance. Open and close a worker conversation, Settings and channel-details panels, member popover/sheet, menu, select list, tooltip and dialog, plus both phone side panes and their scrim at 390. Start sampling before opening/mounting. Record every browser-painted frame, computed animation/transition timing, transforms, opacity, side/alignment, and the bounds of adjacent conversation content/composer. The part stays mounted for its closing motion and leaves after it ends. Normal anchored open/close is 120ms; dialog/sheet open 180ms and close 120ms; conversation, Settings/channel-details and phone panes close 180ms. Scroll the worker panel before closing; its visual copy must retain the reading offset throughout the slide out (Rita F-1). Timing tolerance is one measured frame. Closing reverses its opening transform/fade, with the side fixed from the first visible frame; a declared scale/slide is allowed, a placement flip is not. Only opacity/transform change; neighbours do not shift.

Use the page's running animations and painted-phase frame samples, not a screenshot pixel comparison. Begin observation before the user action so a one-frame disappearance or initial side flip is captured. Preserve frame traces, keyframes and timing for every failure; do not turn an eventual settled-box check into an animation pass.

## B-2: immediate input release and interruption

Close a popover/menu while its closing animation remains active. Immediately click a known underlying control at an overlapping coordinate and verify that control receives the click. Check focus immediately after Escape/close, before waiting for unmount: it is already at the established opener/return target. A closing surface and its descendants cannot receive keyboard or pointer input. Reopen the same part mid-close: motion reverses from the current opacity/transform rather than restarting from its open endpoint or disappearing. Repeat keyboard and pointer/touch dismissal at desktop/phone.

## B-3: settings, system preference, timing and spin

Appearance places Animations after Accent colour, with System (default), Normal, Fast and Off. Change the actual radio choice without reloading. Normal follows the table; Fast halves the same durations and the existing switch/choice-mark/chevron transitions (one measured frame tolerance). Off makes open/close instantaneous within one frame and stops the running worker icon spin. Under System, emulate reduced motion on/off without reload and verify Off/Normal resolution; explicit Normal/Fast/Off override the system preference. Reload and verify the selected choice persists in this browser. Keep loading spinners/usage bars under their existing rules. Use a fresh context to verify System is the default.

## B-4: effect-based regression selection

Shared UI primitives affect the full room view and Settings, not only a single popup. Select existing member-card/popover/sheet, context/menu/select/tooltip/dialog, worker-conversation, phone channels/Members, Settings Appearance, keyboard dismissal/focus-return and menu accessibility cases. Include desktop and phone room surfaces with layout bounds and axe. Existing assertions of eventual removal retain their strict oracle and wait for close completion; a test that requires immediate geometry can choose Off explicitly. List exact files/keys in the run manifest after inspecting Ivan's final diff. This is the focused batch run; any install full suite is separately scheduled by Dave.

## Fail-before plan and evidence

Main lacks the Animations setting and the mirrored close lifecycle. Commit executable cases first; record the exact tester/control heads and command, preserve first failures and distinguish absent controls/product behavior from setup or sampler errors. Candidate acceptance waits for Ivan's merge-ready reviewed head, source/assets identity and rebuilt committed assets. Resource start guard: load below 8, at least 4GB available; isolated scratch/ports/output; preserve all original evidence. AT-345 native acceptance remains ahead of this card.

Cleanup: test-at364 branch/worktree retained for executable cases; no browser run, fixture room or other process created for this case-list checkpoint.

2026-11-29 executable checkpoint: first main run at tester5def6550/control dde18e26a retained under logs/at364/tess/fail-before-5def6550. Desktop three cases fail at absent Animations; phone three are setup failures because Members intercepted More. The local Settings helper closes that pane using the actual close control before proceeding. CARDPOLISH B-5 now waits for Normal close completion and retains the no-motion assertion under reduced/System. Existing drawer-scrim visibility waits already wait for the closing visibility transition and need no oracle change.

Candidate round1 method corrections (first report preserved): B-3 releases both fake-native edit/finish gates before waiting idle. CARDPOLISH B-5 uses the spec's180ms opening for a phone member sheet (desktop anchored card remains120ms). The shared interactive member-card locator excludes inert aria-hidden data-ui-exit copies; actual closing copies stay included in the dedicated frame sampler. These changes update stale test assumptions without weakening motion/focus oracles.

2026-11-29 corrected-method checkpoint: main's exact member-menu accessibility key also fails before opening because the roster Actions control is hover-revealed (AT-369). The catalog helper now hovers its actual person row before clicking; no force click or bounds/a11y exemption. Main control evidence is retained in logs/at364/tess/member-menu-main-708b9962.

2026-11-29 MO-1 clarification (notes 8741da8): select lists mean the page-drawn recipient picker, member/channel mention suggestions and the Reactions emoji picker. A dedicated B-1 pair at 1440/390 samples each list before mount through open and close, demands the 120 ms anchored fade/scale, reverse keyframes, fixed placement and stable neighbours. Reactions uses a real room message; only its fake worker runs. Native select value/keyboard cases remain unchanged because platform option lists are outside MO-1.

2026-11-29 B-2 reopen selector correction: hidden keepMounted menus are outside the painted-close sample. Scope the pre-reopen opacity read to the visible menu; keep the 0 < opacity < 1 precondition and 0.25 continuity limit unchanged. Ivan independently reached this strict-locator error after fixing immediate focus/click-through; the subsequent continuity product finding remains strict.

2026-11-29 B-2 timing correction: await the actual opening animations before Escape so a full 120 ms close exists for the click-through probe. The underlay click remains a physical mouse click. The separate reopen probe invokes the real opener with its DOM click inside the page after two animation frames, avoiding Playwright actionability latency consuming the close interval. No fixed sleep, duration tolerance, focus oracle or continuity threshold changed. Preserve Ivan’s original failed scratch probes.

2026-11-29 original desktop B-1 reaches the same hidden roster Actions precondition in WorkerviewRoom.open (before its first motion assertion). Apply the same proven actual-row hover there; the main accessibility comparison and correction proof locate this shared setup cause. Original desktop timeout remains evidence, not a placement/motion product finding.

2026-11-29 final B-2/list method correction from the combined-head scratch evidence: mention tokens use pressSequentially, since main also ignores Escape after synthetic fill whereas real typing closes. Reopen now samples the exact popup ID until its painted opacity is strictly between 0 and 1, invokes the real opener within that same in-page call/frame, and reads the following frame. The bounded wait does not allow an immediate disappearance or a restart; both strict opacity preconditions and continuity <0.25 stay unchanged.

2026-11-29 continuity phase correction: one full painted frame after reopening includes legitimate easing progress (developer measured 0.252/0.253, versus the arbitrary 0.25 jump bound). Compare the close-frame opacity against the committed reopen opacity in the microtask checkpoint of that same frame, asserting aria-expanded is already true. This tests a discontinuity at reversal rather than the subsequent motion slope. Keep the original 0.25 bound unchanged; no wider tolerance is accepted. Developer’s failed proof4 evidence remains retained.
