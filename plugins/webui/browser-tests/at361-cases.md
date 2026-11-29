# AT-361 browser cases and execution plan

Spec: dev-notes/implementation/2026-11-29-at361-phone-layout-claude.md, frozen; base c0a41881e840505ff94dc010476821df2ecdd796. Draft: dev-notes/design/drafts/at361-phone-layout.html. Tester owns browser cases only.

## Permanent cases

- B-1 / PL-1, PL-3: at 390 with touch, the default top bar is one 48px row with Channels, title, Search, Members, More. Search field starts hidden. Open and close both side panes. Search opens focused; Clear empties without closing; Back and Escape close with focus on Search. A matching result opens the exact message and closes search. Search-open field is 36px and the bar stays 48px.
- B-2 / PL-2: with a recording Notification stand-in granting permission on the loopback fixture (not a claim about OS prompts), open More; Notifications changes Off/On/Off; Sound changes On/Off/On; toggles keep menu open. Outside tap and Escape each close it, Escape returns focus. Settings opens its dialog; closing it restores focus to More at 390. Existing AT-356 B-2 uses non-loopback HTTP and now checks the always-visible PF-2 reason on the Notifications menu row, also after tapping it; dismissal belongs to the menu.
- B-3 / PL-4, PL-5, PL-7: 320, 390, 640 in light/dark, touch: bar 48px, banner 44px, heading 16px/600, addressing min 32px, pills 28px, priority drawn 32px with 13px text, one-line text box min 40px, Attach/Send drawn 32px. Actual tap boxes are at least 44x44, exposed edges receive the control, neighbours do not overlap. Four recipients with Add present occupy one sideways-scrolling strip, priority stays alongside it, page never scrolls horizontally. More is 260px, right-aligned, rows 44px. Search-open remains 48px with field 36px and tap targets meet the same rule. ±1px for specified painted dimensions; no screen-fit or tap-size oracle is weakened.
- B-4 / PL-1..PL-7: existing room-view cases and the layout-bounds/accessibility walks below. This is focused acceptance, not the install suite.

## Expected fail-before (source inspection; browser proof pending)

On base c0a41881e the phone has an expanded search input, direct bell/sound/Settings buttons and no More menu or composer-box. B-1 must fail the collapsed-search/new-row checks; B-2 cannot open More; B-3 fails the compact region geometry/new composer region. Intended updated phone entry points fail on old main because it lacks Search/More; old desktop behavior stays asserted. Record actual commands, exact heads and errors before any candidate run. These are predictions, not executed browser verdicts.

## Existing-case updates from the effect

Settings moved into More at <=640: every direct Settings entry in the files listed below now uses the shared phone-controls entry helper; wider windows still use the original button. Keyboard-only Settings paths enter More and choose Settings with End/Enter; focus returns to the visible More entry point. No Settings form, permission, storage, worker or receipt assertions are removed.

Search collapsed: search.spec, attachsearch, feedback, followups, mentions, jumpto-cross-channel, keepplace.real, pagefix1.real, s1s2.real and the catalog's search-results surface open Search first at <=640. Escape returns to Search on phone, input on desktop. Desktop search dismissal and geometry assertions stay. Phone search covers the viewport, so feedback closes it with Back before resuming the composer.

Preferences moved: preference-controls uses More rows on phone and original buttons on desktop. notification-permission, at356-phone-fixes and profile-settings assert the menu's visible state/reason; owner-notes5 uses the shared Sound action. Tests which read unchanged permission state on the retained hidden desktop bell explicitly include that hidden element; actions use visible menu controls.

Composer changed: feedback's phone Attach assertion uses the in-box layout; its desktop below-input assertion stays. message-composer-polish's many-name case asserts one sideways-scrolling strip instead of requiring all seven pills to fit the page simultaneously; exact recipients, removable long name, controls and no page scroll remain checked.

Files changed in the initial tester batch:

- plugins/webui/browser-tests/accent.spec.ts
- plugins/webui/browser-tests/agents-after-restart.spec.ts
- plugins/webui/browser-tests/at219-restart-settings.real.spec.ts
- plugins/webui/browser-tests/at338.spec.ts
- plugins/webui/browser-tests/at356-phone-fixes.spec.ts
- plugins/webui/browser-tests/attachments.spec.ts
- plugins/webui/browser-tests/attachsearch.spec.ts
- plugins/webui/browser-tests/browser-storage.spec.ts
- plugins/webui/browser-tests/catalog-surfaces.ts
- plugins/webui/browser-tests/channel-pane.spec.ts
- plugins/webui/browser-tests/dsys1-keyboard.spec.ts
- plugins/webui/browser-tests/feedback.spec.ts
- plugins/webui/browser-tests/followups.spec.ts
- plugins/webui/browser-tests/history-autoload.spec.ts
- plugins/webui/browser-tests/jumpto-cross-channel.spec.ts
- plugins/webui/browser-tests/keepplace.real.spec.ts
- plugins/webui/browser-tests/managed-live.spec.ts
- plugins/webui/browser-tests/mentions.spec.ts
- plugins/webui/browser-tests/message-composer-polish.spec.ts
- plugins/webui/browser-tests/next-slice.real.spec.ts
- plugins/webui/browser-tests/no-silent-failures.spec.ts
- plugins/webui/browser-tests/notification-permission.spec.ts
- plugins/webui/browser-tests/onestream.real.spec.ts
- plugins/webui/browser-tests/owner-notes.spec.ts
- plugins/webui/browser-tests/owner-notes5.spec.ts
- plugins/webui/browser-tests/pagefix1.real.spec.ts
- plugins/webui/browser-tests/pagepaths-helpers.ts
- plugins/webui/browser-tests/pagepolish.real.spec.ts
- plugins/webui/browser-tests/pagetidy.real.spec.ts
- plugins/webui/browser-tests/pagetidy.spec.ts
- plugins/webui/browser-tests/plainwords.real.spec.ts
- plugins/webui/browser-tests/pluginpage-fixture.ts
- plugins/webui/browser-tests/preference-controls.ts
- plugins/webui/browser-tests/profile-settings.spec.ts
- plugins/webui/browser-tests/reactions.spec.ts
- plugins/webui/browser-tests/readscroll-fixture.ts
- plugins/webui/browser-tests/readscroll.real.spec.ts
- plugins/webui/browser-tests/real-room.spec.ts
- plugins/webui/browser-tests/receipt-display.spec.ts
- plugins/webui/browser-tests/restructure.spec.ts
- plugins/webui/browser-tests/room-instructions.spec.ts
- plugins/webui/browser-tests/room.spec.ts
- plugins/webui/browser-tests/s1s2.real.spec.ts
- plugins/webui/browser-tests/scaledisk-notice.real.spec.ts
- plugins/webui/browser-tests/search.spec.ts
- plugins/webui/browser-tests/settings-access.spec.ts
- plugins/webui/browser-tests/shell.spec.ts
- plugins/webui/browser-tests/themesnap.real.spec.ts
- plugins/webui/browser-tests/tidytext.spec.ts
- plugins/webui/browser-tests/trusted-clients-real.spec.ts
- plugins/webui/browser-tests/trusted-clients-visual.spec.ts
- plugins/webui/browser-tests/trusted-clients.spec.ts
- plugins/webui/browser-tests/ui-polish-r2.spec.ts
- plugins/webui/browser-tests/uifix2-cases.spec.ts
- plugins/webui/browser-tests/w1w2-helpers.ts
- plugins/webui/browser-tests/workers.spec.ts

New files: at361-phone-layout.spec.ts, phone-controls.ts, this case list.

## Focused selection and scheduling

Wait for Wanda's full-suite lane release; no Playwright, browser, catalog or container commands before it. Start load <8, available RAM >=4GB; use isolated outputs/ports. Fail-before: new B-1..B-3 on committed main assets with tester overlay; preserve original failures. Candidate: reviewed current head + exact tester tip first in own detached worktree, verify product patch identity and assets, no local asset rebuild. Retest fixes only by their delta while carrying unchanged proof with identity.

Functional selection: at361-phone-layout, at356-phone-fixes, search, attachsearch, feedback, shell, room, for-you, mentions, questions, composer-sizing, composer-reply, replycaret, message-composer-polish, recipient-picker, phone-targets, dsys1-keyboard, profile-settings, notification-permission, message-sound, owner-notes and owner-notes5 recipient/preference cases. The Settings entry helper's administrative form callers are maintenance updates; their unchanged downstream feature flows are not all rerun for this navigation change. Final grep/manifest lists exact selected keys.

Bounds/a11y surfaces from the shared bar/composer effect: room-global, room-long-channel, room-for-you, room-mentions, room-questions, question-detail, search-results, composer-urgent, composer-reply, composer-reply-all, room-eight-recipients, recipient-picker, roster, human-status-popover, settings-general, room-message-actions. The dedicated phone-more surface in bounds-extras covers More in both walks (skips >640 widths). Bounds uses existing 1440/900/390 widths and both themes; a11y uses existing 1440/390 widths, both themes/accents. B-3 owns 320 and 640, plus a 641→640→641 mouse boundary pair proving the breakpoint and restoration of desktop controls/layout. Wider views retain their existing geometry/tab behavior. No full browser suite or catalog selected.

Evidence: teamup-work/logs/at361/tess; one consolidated manifest separates main control, candidate, first failures, corrected subsets and carried passes. Review/V-1 must be approved at the tested product head before acceptance. Narrow-mouse hint decision remains Alice/Ian's open question; current new cases use touch as specified.

Cleanup: no browser/container/process started while writing. Temporary typecheck config removed before commit; only tester paths committed. Retain test-at361 worktree/branch and logs for the scheduled runs, then remove owned worktrees/branch after landing and retain logs until next install smoke.

## Static validation

Targeted strict TypeScript check passes for the new cases, phone-controls, at356-phone-fixes, preference-controls, search, notification-permission and feedback. All changed TypeScript files additionally pass compiler syntax/transpile diagnostics. Attempting a single strict check over every edited historical real-server spec also reaches their existing undeclared Node modules/globals and JS fixtures; that is not a passing whole-browser-tree typecheck. No new dependency or ambient shim was committed. Temporary check config is removed.

Current reviewed product candidate: `44f6148c97e5a4a357836b59e041f685ac6c22e0` (Rita approved the four-commit range). Latest requested additions are explicit 641/640 breakpoint coverage and More focus after Settings closes. Browser verdicts remain pending Wanda’s lane release.

Preparation validation: targeted strict TypeScript check passes for the new spec/helper, AT-356, preference controls, search, notification permission, feedback and bounds extras (with the existing browser environment declarations). All 59 changed TypeScript files pass compiler syntax diagnostics; git diff --check passes. A broader strict check hits existing missing Node/fixture declarations and historical typing errors, so no whole-browser-tree typecheck pass is claimed. Temporary check config is removed before commit.

Boundary discriminator explicitly requires Notifications, Message sound and Settings visible with no More at 641; Search, Members and More visible with direct bell/sound/Settings hidden at 640. This guards the surviving usePhone 700px mutation.

First stable-run maintenance findings: phone Search Tab now reaches Clear before the unchanged scope radio; recipient geometry compares the 28px painted pill against the plus control’s painted area while independently retaining its >=44px tap box, and verifies containment of the scrolling strip rather than forcing a long child to fit. Shell More matching is exact to exclude Show more. First failures remain in candidate-87ce76e47-window; only corrected keys rerun. Current PL-6 ruling also explicitly checked at mouse width640: key hint hidden regardless of pointer. Settings focus failures are product findings, not relaxed.

B-3 method correction: scroll each control into view before probing the minimum44px area; probe actual hit ownership, including pseudo-element/label extensions, instead of treating DOM border-box size as the hit-area oracle. Menu static measurements wait for finite animations to finish. Search36px means painted area (subtract transparent borders); minimum44px hit probes stay unchanged. Original offscreen/animation diagnostics are preserved. Targeted strict tsc passes for new geometry/search/recipient updates; including shell reaches pre-existing demo-room.mjs declaration and self-referential document typing errors, so no shell strict pass claimed.

Bounds method ruling (Alice, notes 62fe634): at phone widths, only the listed PL-5 compact controls with padding-box paint and fully transparent borders use their painted rectangle. Actual outer rings, painted overflow, text clipping and a11y remain checked. B-3 still independently probes 44 px hit areas and neighbouring-control ownership. The eleven original failed bounds surfaces require a focused delta.

B-2 readiness correction: after reopening More, await the visible menu before sending Escape. This exercises dismissal of an open menu rather than sending Escape before it mounts; no fixed sleep or oracle change. The first run is retained.

Rita's data-scroll review note: B-3 explicitly asserts five Remove controls and one Add control after selecting the overflowing multi-pill fixture, scrolls each into reach, probes its >=44px hit region and compares Remove/Add rectangles for overlap at that scroll position. The same checks cover the default recipient fixture. This coverage is independent of the bounds scroller exemption.

Fixture correction for the explicit multi-pill probe: select four of five recipients, keeping one available so Add stays present. Assert four Remove controls plus one Add; all hit-area/overlap and overflow assertions remain unchanged. Selecting every candidate legitimately hides Add and did not exercise the intended adjacent-control fixture.

F-4 direct coverage: at320/390/640 in both themes, For you and Questions keep44px banners, the Mark all button/switch are drawn32px, and all banner buttons independently pass44px hit probes. Layout bounds and a11y remain separate.

Design review notes4af7648: all four phone banners44px; Edit drawn32px. B-3 covers channel plus For you/Mentions/Questions at320/390/640 both themes, ensures controls'44px vertical extent lies inside the banner and switch halves do not overlap and the divider gap is at most 1px (Alice notes344c5d7). Existing hit probes unchanged. Catalog phone predicate now<=640 so the640 fixture opens navigation. Prior40px results remain preserved in logs; no new browser run until the reviewed redesign head.
