# Catalog baseline mapping

Changelog: 2026-12-04 — AT-500 updates the Settings Room nominal scene to the plain-words switches and their new order; the screenshot remains a visual-review reference, not a pixel gate.

Changelog: 2026-11-29 — AT-352 removes the room-name row from Settings General; the Room tab remains the only settings surface that shows and edits `Room name`, with no pixel gate or reference retake.

Changelog: 2026-11-18 — Correct the AT-323 roster gauge rule references to CP-8; classifications and PNGs are unchanged.

Changelog: 2026-11-18 — AT-323 CARDPOLISH retakes 42 dark references (32 desktop, 10 phone) and adds `usage-popover` for both viewports; every key is classified below. The 1% screenshot oracle is unchanged.

Changelog: 2026-11-18 — AT-321 WORKERUI retakes seven dark references (desktop-1440 `member-card-worker`; phone-390 `member-card-worker`, `member-card-historical`, `member-card-human-long`, `member-menu`) and adds the `worker-panel-conversation` and `worker-panel-commands` scenes (desktop-1440, phone-390); see the AT-321 section at the end.

Changelog: 2026-11-17 — AT-319 PAGETIDY retakes five dark references (desktop-1440 `settings-general`; phone-390 `settings-general`, `settings-attachments`, `human-status-popover`, `room-reply-chain`) and adds the `settings-room` scene (desktop-1440, phone-390); see the AT-319 section at the end.

Changelog: 2026-11-10 — AT-305 SCENESETTLE retakes one dark reference (phone-390 `room-reply-chain`) from the settled actual: the open reached the latest message, so R-2 has marked the channel read and MB-9 offers `Next unread channel: # global`; the old reference caught the page before that marking (about 30% of runs on main). Alice's ruling 2026-11-10; see the AT-305 section at the end.

Changelog: 2026-11-07 — AT-303 PAGEPOLISH retakes 20 dark references (11 desktop-1440, 9 phone-390: 12 M-1, 6 M-3 with A-1, 2 emoji-picker) and removes the two `reaction-detail` keys (the dialog is gone); see the AT-303 section at the end.

2026-11-07 — AT-298 READSCROLL retakes 44 dark references (30 desktop-1440, 14 phone-390) from the unchanged screenshot assertions at the composed head; see the AT-298 section at the end.

2026-11-07 — AT-298: the phone `room-long-channel` precondition pins only the pointer (R-6 gives the first unread the reading focus).

2026-11-06 — reviewer P3: row62 documents the settled global badge14, preserving its PNG/assertions and distinguishing initial15.

2026-11-06 — AT-297 part2 classifies72 further dark keys, preserves worker-limit scene coverage through the current report, and retakes from candidate actuals.

2026-11-06 — AT-297 classifies and retakes eight dark catalog references on the pinned container route, with settled summaries and deterministic Access countdown.

All scenes and the 1% screenshot tolerance remain unchanged. Retakes use the stable actual PNG emitted by the unchanged screenshot assertion, rather than the earlier pre-detector preview shot. Reference rendering uses the runner's pinned Playwright container for both viewports. Exact-base investigation established all eight differences already at product base2afeaf92 on that route; room-global expected/actual/diff images equal current-main control. No interval page regression was found. The worker1 avatar artwork is pixel-identical in the three desktop pairs; only its vertical position moved with layout.

The old references predate the unread-summary reader. MB-7 now uses the full summary, not the fixture's bounded inbox tail. Section10.5/MB-8 capture the initial unread entry once; MB-8a keeps its divider at the captured message. Later Seen changes update badges, not that entry. The catalog now lets its seeded clock advance and explicitly waits for the summary refresh owed after Seen; the fixed-Date.now setup incorrectly kept badges at initial values. `catalog-mailbox` attachments preserve the actual post-Seen summary per scene.

| Dark key | Differences and classification |
|---|---|
| desktop-1440 / room-global | **Page rules:** captured bar3→15 and webui badge2 follow MB-7/MB-8; settled global badge follows post-Seen summary rather than old bounded-inbox1 or the broken fixed-clock15. **Route:** narrower/lighter text, wrapping and clipping expose the preceding mention's ordinary Seen footer (W5-2); no added receipt record. |
| desktop-1440 / room-image-attachment | **Page rules:** MB-7 captures msg_071/count15; MB-8/MB-8a place its divider earlier than this viewport, replacing the old mention-target divider. Badges follow the settled summary. **Route:** typography, wrapping, row positions and clipping. **Fixture:** generated PNG compression supplies37222 bytes instead of old host37095; CO-18/§0 correctly format36.3KB instead of36.2KB. Supplied metadata is retained accurately. |
| phone-390 / room-image-attachment | Same captured target/bar/divider rules and generated attachment bytes as desktop. **Route:** typography, wrapping, spacing and vertical clipping. Summary settlement applies even with sidebar badges hidden. |
| desktop-1440 / room-reply-chain | **Page rules:** summary includes webui chain1/count2, unlike the old bounded inbox; MB-8a supplies its divider and MB-7 supplies settled badges. Same reply text and quotes (MD-5) and receipts (W5-2). **Route:** typography, wrapping and spacing. |
| phone-390 / room-reply-chain | **Page rules:** bar2 appears because the captured chain1 target's top is above this viewport (MB-8/MB-8a); quote/receipt data remain governed by MD-5/W5-2. **Route:** text wrapping and vertical clipping. |
| phone-390 / settings-access | **Route:** typography, tab extents and field layout. **Tester timing:** pairing countdown uses elapsed performance.now, which the old fixed Date.now did not freeze. Capture now occurs exactly two elapsed seconds after the normal code refresh, with the real countdown asserted at9:58; it is neither hidden nor replaced. Mailbox and scroll timers settle before countdown time pauses. |
| phone-390 / settings-diagnostics | **Tester fixture:** nominal catalog supplies healthy StorageDiagnostics derived from the actual generated attachment payload lengths and the default 5 GiB warning threshold, with the existing allowlist and operator permission preserved. Missing endpoint formerly returned404 and correctly produced an unintended nominal-scene error (§18.4). The healthy response removes that alert. **Route:** typography and plugin-card wrapping/layout. Failure rendering is not weakened. |
| phone-390 / dialog-new-channel | **Page rule:** P-8 focuses header Close. Focus capture observes Close inside the open dialog, :focus-visible=false, after pointer activation; the old Name ring is stale. A focused-Close assertion protects the rule. **Route:** typography and field/button extents/positions. |

Source classification: aaded838 introduced the required summary source after the65c5b3c6 golden era; d75544dc introduced the required storage read. Source-derived distinctions were checked against retained base/current traces and screenshots. Generated-PNG length is observed; no unverified compression-library version cause is asserted.


## Part2: 72 additional keys

Alice’s expanded AT-297 ruling classifies each old reference against exact-main control. The candidate’s72 screenshot-only failures are the same72 on main; no candidate-only failing key. All72 expected/actual/diff pairs were reviewed by eye:20 rendering-only,52 content. No pair exceeds10% (maximum6.85%). Every rendering-only key is listed as **route** below; source-backed content includes its rule or tester setup disposition. Scenes and1% tolerance are unchanged; no case is dropped.

References use the stable screenshot-assertion actuals from exact34da328f with settled summaries/clock, not the frozen-clock main-control actuals. Seventy actuals carry from that full catalog. The two member-card-worker actuals are fresh after the L-15 setup correction: this scene’s existing runtime.limits windows (five_hour42%,weekly71%, same identities/reset/observation metadata) are supplied through worker.limits in both snapshot/live members before connection. Managed bars read that report. Permanent visible meter assertions protect42%/71% in both themes/viewports. No empty-card reference was accepted. The correction is scoped to this scene so the other fixtures and surfaces stay as captured.

Additional source classification: R-52/R-42 explain the busy worker’s Change model action and its ordinary model icon; identical3964 emoji codepoint/name pairs, source blobs and category order establish font-route artwork/tofu differences. No exact font-version cause is claimed. L-15 establishes the fixture omission rather than a product defect. Other content follows MB-7/8/8a, CO-18, P-8 and the part1 setup proofs. Retained external evidence: logs/AT297/classification-72/{sheet.html,sheet.json,classification.md}, uma-source/additional-content.md, part2/{retake-manifest.json,limits-before,limits-after}. Manifest old/new hashes bind every reference to its stable assertion actual. Independent review must sample≥10 route pairs and every pair>10% (none here).

| Dark key | Per-key disposition |
|---|---|
| desktop-1440 / room-long-channel | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same long-channel message/divider/Seen receipt; composer wrapping and channel-name clipping follow route width. |
| desktop-1440 / room-for-you | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same For you message list and timestamps; route wrapping/clipping. |
| desktop-1440 / room-mentions | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same mention identity, text and timestamp; route wrapping. |
| desktop-1440 / room-questions | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same Needs your answer 1 / Answered tabs and question batch; tab row fits beside heading after width change. |
| desktop-1440 / question-detail | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same two questions/options, empty inputs and Submit answers; route geometry. |
| desktop-1440 / room-long-message | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Captured unread bar 3→15 (MB-8); same long-message text and Show more clamp. |
| desktop-1440 / room-urgent-and-low | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Captured unread bar 3→15 (MB-8); attachment 36.2→36.3 KB (CO-18); same priority/reaction/receipt content. |
| desktop-1440 / room-receipts-popover | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Captured unread bar 3→15 (MB-8); same eight receipt members/statuses; route wrapping. |
| desktop-1440 / room-message-actions | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Captured unread bar 3→15 (MB-8); attachment 36.2→36.3 KB (CO-18); same action icons. |
| desktop-1440 / emoji-picker | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Captured unread bar 3→15 (MB-8). Emoji artwork/fallback boxes are route rendering: all3964 codepoint/name pairs and categories agree across host/main traces; literal U+1FAE0/U+1FAEB unchanged. |
| desktop-1440 / reaction-detail | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Captured unread bar 3→15 (MB-8); same thumbs-up, two members and Close; route position. |
| desktop-1440 / room-eight-recipients | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Captured unread bar 3→15 (MB-8); same eight recipients/priority/reactions; ordinary footer clipping (W5-2). |
| desktop-1440 / composer-urgent | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Captured unread bar 3→15 (MB-8); same Urgent composer and question batch; preceding Seen footer exposed by route clipping (W5-2). |
| desktop-1440 / recipient-picker | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same 13 recipients and search focus; truncation follows route width. |
| desktop-1440 / search-results | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same dashboard query, one result and one attachment; ordinary footer/background clipping follows route. |
| desktop-1440 / roster | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Captured unread bar 3→15 (MB-8); same roster members; preceding Seen footer exposed by route (W5-2). |
| desktop-1440 / member-card-worker | **content** — Visible sidebar unread counts differ under MB-7. L-15 moved managed limits to worker.limits. Old fixture leaves that empty while runtime.limits retains42%/71%. Scene-only setup now supplies the same two windows through worker.limits in snapshot/live. Both meters42/71 pass in desktop/phone, dark/light; corrected stable assertion actual replaces empty-card actual. |
| desktop-1440 / member-card-historical | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same historical member, last-seen/observed time and Delivery Active; route wrapping. |
| desktop-1440 / member-card-human-long | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same long human name and Online/Busy status; route wrapping. |
| desktop-1440 / settings-general | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same settings values and fields; route position/clipping. |
| desktop-1440 / settings-access | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Main countdown 9:57 versus expected 9:58; candidate uses proved post-settlement deterministic 9:58 capture (setup-proof.md). Same trusted-browser values. |
| desktop-1440 / settings-attachments | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Total and row 36.2→36.3 KB from actual generated payload (CO-18); same file identity. |
| desktop-1440 / settings-plugins | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same plugin states/actions; route layout. |
| desktop-1440 / settings-diagnostics | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Main adds This no longer exists alert from missing nominal storage fixture 404 (§18.4); candidate healthy schema-shaped fixture removes it (setup-proof.md). |
| desktop-1440 / member-menu | **content** — Visible sidebar unread counts differ under MB-7. R-52/R-42: retained trace shows running/busy worker, matching host, opencode-service change_model:true. Change model is required; accompanying model chip-outline/pins icon is its ordinary icon (not a separate gear capability). Old reference is stale. |
| desktop-1440 / human-status-popover | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same Available/Busy/Away options and 10-minute idle setting; route position. |
| desktop-1440 / dialog-remove-worker | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same removal copy, Conversation Keep selection and buttons; route layout. |
| desktop-1440 / dialog-dismiss-member | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same removal/history copy and buttons; route layout. |
| desktop-1440 / dialog-change-model | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same model selection, focused select and idle state; route width. |
| desktop-1440 / dialog-add-agent | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same template/app/model/effort/auto-compact/folder and empty fields; Description becomes visible through route clipping. |
| desktop-1440 / dialog-add-existing | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same template/conversation/auto-compact and empty fields; route clipping. |
| desktop-1440 / dialog-channel-details | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Attachment total/row 36.2→36.3 KB (CO-18); same channel/instruction/revision/update text. |
| desktop-1440 / dialog-archive-channel | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same channel, archive warning and membership list; route wrapping/clipping. |
| desktop-1440 / dialog-delete-channel | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same channel, deletion warning and membership list; route wrapping/clipping. |
| desktop-1440 / dialog-restart-confirmation | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Same working worker, not-connected count 1, restart copy and buttons; route layout. |
| desktop-1440 / state-disconnected | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Captured unread bar 3→15 (MB-8); same reconnecting alert/offline state; route clipping. |
| desktop-1440 / dialog-new-channel | **content** — Visible sidebar unread counts differ (MB-7 full summary: global 15 and webui 2 versus old bounded-inbox badges). Old Name focus ring absent; current header Close is visible and initially focused without focus-visible ring (P-8; original-eight focus proof). Same form fields. |
| phone-390 / room-global | **content** — Captured unread bar 3→15 (MB-8); same question batch/options/receipts; route wrapping. |
| phone-390 / room-long-channel | **route** — Same channel title, question badge 1, divider, first message and Seen receipt; route wrapping/clipping only. |
| phone-390 / room-for-you | **route** — Same For you text/list/timestamps and attachment label; route wrapping/clipping only. |
| phone-390 / room-mentions | **route** — Same mention identity/text/time; route wrapping only. |
| phone-390 / room-questions | **route** — Same Needs your answer 1 / Answered and question batch; route layout only. |
| phone-390 / question-detail | **route** — Same questions/options/empty fields and Submit answers; route glyph/geometry only. |
| phone-390 / room-long-message | **content** — Captured unread bar 3→15 (MB-8); same clamped text/Show more; route layout. |
| phone-390 / room-urgent-and-low | **content** — Captured unread bar 3→15 (MB-8); same Urgent/Low, reactions 2/1 and receipt content. |
| phone-390 / room-receipts-popover | **content** — Captured unread bar 3→15 (MB-8) behind popover; same eight members/statuses; route wrapping. |
| phone-390 / room-message-actions | **content** — Captured unread bar 3→15 (MB-8); same Reply/Reply all/Add reaction/Copy text actions/icons. |
| phone-390 / emoji-picker | **content** — Captured unread bar 3→15 (MB-8). Emoji artwork/fallback boxes are route font rendering:3964 identical codepoint/name pairs, unchanged category; no replacement character supplied. |
| phone-390 / reaction-detail | **content** — Captured unread bar 3→15 (MB-8); same thumbs-up/two members/Close. |
| phone-390 / room-eight-recipients | **content** — Captured unread bar 3→15 (MB-8); same recipient identities/priority/reactions; route truncation. |
| phone-390 / composer-urgent | **content** — Captured unread bar 3→15 (MB-8); same Urgent composer and question batch. |
| phone-390 / recipient-picker | **route** — Same 13 recipients, search focus and member identities; route truncation only; unread badges/bar covered. |
| phone-390 / search-results | **route** — Same dashboard query, one result/attachment and timestamp; route height exposes ordinary background text only. |
| phone-390 / roster | **route** — Same roster members/status/task text and avatar artwork; route wrapping/clipping only. |
| phone-390 / member-card-worker | **content** — L-15 moved managed limits to worker.limits. Old fixture leaves that empty while runtime.limits retains42%/71%. Scene-only setup now supplies the same two windows through worker.limits in snapshot/live. Both meters42/71 pass in desktop/phone, dark/light; corrected stable assertion actual replaces empty-card actual. |
| phone-390 / member-card-historical | **route** — Same historical member/time/activity/delivery fields; route sheet height only. |
| phone-390 / member-card-human-long | **route** — Same long human name and Online/Busy; route wrapping/sheet height only. |
| phone-390 / settings-general | **route** — Same settings values; lower field and clipped tab labels exposed by route geometry only. |
| phone-390 / settings-attachments | **content** — Total and row 36.2→36.3 KB (CO-18); same file/count/time; route typography. |
| phone-390 / settings-plugins | **route** — Same plugin states/actions; clipped tab labels follow route width only. |
| phone-390 / member-menu | **content** — R-52/R-42: retained trace shows running/busy worker, matching host, opencode-service change_model:true. Change model is required; accompanying model chip-outline/pins icon is its ordinary icon (not a separate gear capability). Old reference is stale. |
| phone-390 / human-status-popover | **content** — Settled candidate sidebar global badge 2→14 and new webui 2 (MB-7; summary through213 after Seen, initial through212 was15); same status options/idle setting. The retained main-control triptych shows the initial15, not the candidate reference. |
| phone-390 / dialog-remove-worker | **route** — Same worker-removal copy, Conversation Keep and buttons; same background roster; route wrapping only. |
| phone-390 / dialog-dismiss-member | **route** — Same member-removal/history copy/buttons and background roster; route geometry only. |
| phone-390 / dialog-change-model | **route** — Same model selection/focus and change-model copy; title fits after route width change. |
| phone-390 / dialog-add-agent | **route** — Same template/app/model/effort/auto-compact/folder and empty inputs; Description label exposed by route clipping only. |
| phone-390 / dialog-add-existing | **route** — Same template/conversation/auto-compact/empty fields; sheet position/clipping only. |
| phone-390 / dialog-channel-details | **content** — Attachment total/row 36.2→36.3 KB (CO-18); same channel/instruction/revision/update content. |
| phone-390 / dialog-archive-channel | **route** — Same archive warning/channel/membership list; route wrapping and clipping only. |
| phone-390 / dialog-delete-channel | **route** — Same delete warning/channel/membership list; route wrapping and clipping only. |
| phone-390 / dialog-restart-confirmation | **route** — Same restart copy/working worker/not-connected count 1/plugin state; route wrapping only. |
| phone-390 / state-disconnected | **content** — Captured unread bar 3→15 (MB-8); same reconnecting alert/offline composer state; route wrapping. |

Cleanup: no runtime artifacts belong in this mapping. Run evidence is retained outside the repository until installation smoke; the delivery PM owns landing and final worktree cleanup.


## AT-298 READSCROLL: 44 dark references

Scenes, the 1% tolerance and every assertion are unchanged, except one precondition (below). Each reference is the stable actual of its unchanged screenshot assertion on the pinned container route at the composed head (product `8a28c8aa`), after viewing every expected/actual pair. Alice's ruling (spec 73f322d): the scenes that open `# global` with unread now correctly open at the first unread (R-6), and the `Sent` footers come from the messages now in view; this is the spec's change, not a defect.

What changed in every pair, and nothing else:
- **Page rule (R-6):** `# global` opens with its first unread (`opencode-worker a1b2c3`, "Status update 71") at the top and the reading focus on it; the `15 unread messages` bar is consumed. Behind dialogs, popovers and settings panels the conversation is the same view. In `emoji-picker`, `reaction-detail`, `room-long-message`, `room-message-actions`, `room-receipts-popover` and `room-urgent-and-low` the scene reaches a later message, so the open row's badge has dropped as rows were passed (R-1).
- **Footers:** unread messages show `Sent` (nobody has seen them); passed messages show `Seen by Owner`.
- **Phone `room-for-you`:** the `Mark all as read` action (R-10) appears under the heading.
- **Sidebar (desktop):** rows keep their old height (30.2 px, measured on the scratch room with the hover trigger at 24 px and zero width until hover or focus), and the open row shows its unread badge while it is not hovered. Phone touch rows are unchanged at 44 px and the drawer is closed in these scenes.

Keys. Desktop-1440: composer-urgent, dialog-add-agent, dialog-add-existing, dialog-change-model, dialog-channel-details, dialog-dismiss-member, dialog-new-channel, dialog-remove-worker, emoji-picker, human-status-popover, member-card-historical, member-card-human-long, member-card-worker, member-menu, reaction-detail, room-eight-recipients, room-global, room-image-attachment, room-long-message, room-message-actions, room-receipts-popover, room-urgent-and-low, roster, search-results, settings-access, settings-attachments, settings-diagnostics, settings-general, settings-plugins, state-disconnected. Phone-390: composer-urgent, emoji-picker, reaction-detail, room-eight-recipients, room-for-you, room-global, room-image-attachment, room-long-message, room-message-actions, room-receipts-popover, room-reply-chain, room-urgent-and-low, search-results, state-disconnected.

Not changed: `room-long-channel` (both viewports) still matches its reference. The phone case's precondition `.message-row:hover, .message-row:focus-within` count 0 became `.message-row:hover` count 0: R-6 gives the first unread the reading focus when the channel opens, so only the pointer can be pinned; the S-3 intent (no pointer over a message) is kept. Evidence: logs/readscroll/final/{catalog-run1.log,catalog-run1-results,sheets}.

## AT-303 PAGEPOLISH (2026-11-07)

Reference: page head 977a262e on tester tip 0bc3fa58, container route. The catalog gave 140 of 160 matching; the 20 below differ and are retaken from the stable actual of the unchanged screenshot assertion (a second run reproduced every difference pixel for pixel, except the picker, which changed with the E-5 fix). The two `reaction-detail` keys (desktop-1440, phone-390) are removed with the surface: R-1 replaced the dialog with a chip tooltip.

| Dark key | Classification |
|---|---|
| 12 keys, 7 desktop-1440 and 5 phone-390: room-global, composer-urgent, roster, member-card-worker, member-card-historical, member-card-human-long, state-disconnected (desktop); room-global, room-image-attachment, composer-urgent, search-results, state-disconnected (phone) | **M-1 only:** a message row's highlight is inset 2 px (padding 6 to 4, margin 0 to 2). In these scenes the message list scrolls a row's own box to a fixed place, so every row's text sits exactly 2 px higher (measured on room-global desktop: best vertical match at -2 px, residual 0.99 grey levels; row pitch unchanged). The cards and the state differ only in that background. Alice, 14:03: this reading of M-1 is intended. |
| 6 keys, over the channel details panel: dialog-channel-details, dialog-archive-channel, dialog-delete-channel on desktop-1440 and phone-390 | **M-3 and A-1 in the panel, plus the M-1 background.** `Position in sidebar` with Move up and Move down is gone (M-3), so the fields above sit about 88 px higher. The attachment list gained `Search files` and the `1–1 of 1` Previous/Next pager (A-1). The message list behind the panel shows the M-1 offset as above. |
| desktop-1440 and phone-390 / emoji-picker | **Picker redesign (E-1..E-6, layout sheet):** search field with a magnifier, one row of icon categories, Recent with Clear all, nine titled sections, an empty 48 px footer. At the retake no emoji is drawn as a replacement box (E-5, the colour method); the earlier retake had one hex-digit box in row 2. |

## AT-305 SCENESETTLE: one retake

| Dark key | Classification |
|---|---|
| phone-390 / room-reply-chain | **Page rules:** the open reached the latest message of # webui (probe: scroller bottom 0 px from the end, `msg_real_chain3` loaded), so R-2 marks the channel read with no dwell, and MB-9 offers `Next unread channel: # global` under the last message. The old reference was taken before that marking. Same pixel difference (13010) in every failing run on main and on the candidate; the retake is the settled actual of the unchanged screenshot assertion. |


## AT-319 PAGETIDY: 5 retakes and 2 new references

References are the actuals of the unchanged screenshot assertion on the pinned container route, at page head `44c793f4`, reviewed by eye against the expected image. Each difference follows the spec (dev-notes `2026-11-17-pagetidy-...contract-claude.md`):

| Dark key | Page rule |
|---|---|
| desktop-1440 and phone-390 / settings-general | TD-7, TD-9: the tab strip gains `Room`; General holds Appearance, Notifications and Messages only, with no room-name row. `Reload` shows disabled once the configuration is read; main's own capture shows the same (`logs/pagetidy/settings-base/`), and the old reference's enabled state predates that. |
| phone-390 / settings-attachments | TD-7: the tab strip gains `Room`. **Stale reference, not AT-319:** the old reference predates the list's `Search files` box and its `Previous`/`Next` and `1–1 of 1` paging row, which `AttachmentList` already shows on main, and shows `Reload` enabled where main now shows it disabled once the configuration is read. The retained main-control capture (`logs/pagetidy/settings-base/`) shows the same controls and the same disabled `Reload`; the old reference passed on main only inside the 1% tolerance. |
| phone-390 / human-status-popover | TD-1, TD-2: the sidebar rows lose the pencil and the open row shows its badge with `⋯` 4 px left of it; TD-6 removes the `Next unread channel` button, so the list sits higher. **Global badge 14 → 15 is not an AT-319 change:** at capture the global badge reads 15 on both main and the candidate, with the same three reads (`snapshot`, `messages` through 212, `unread`) and no Seen request before the picture (`logs/pagetidy/popover-diag.md`); the old reference's 14 passed on main only inside the 1% tolerance, which a one-digit badge fits within. The initial 15 / settled 14 pair above concerns the scenes that open a channel through the settle helper, not this one. |
| phone-390 / room-reply-chain | TD-6: the `Next unread channel` bar above the composer is gone. |
| desktop-1440 and phone-390 / settings-room (new) | TD-10 to TD-13, TD-L2, updated by AT-500: the Room tab on the nominal room, with `Stop the room after` at 15 minutes so its Default line shows, plus the plain-words switches in the specified order. The scene answers `GET /v1/config` with the full table (page route in `catalog.spec.ts`); the first capture is the scene's own screenshot. |

All other scenes pass unchanged. The scene `dialog-channel-details` and the archive/delete dialogs now open through the row menu and the header's Edit channel button (TD-3, TD-5).

## AT-321 WORKERUI

Retaken from the stable actual of the unchanged screenshot assertion at the composed head (`workerui` 9b88c293 with the tester commits first), on the runner's pinned container route. Every pair was viewed by eye against the spec (C-1). Dark references only, as for every scene. `roster`, `member-card-human-long` on desktop, `member-card-historical` and `member-menu` on desktop pass within the 1% tolerance and keep their references.

| Dark key | Classification |
|---|---|
| desktop-1440 / member-card-worker | **Page rules:** the card follows layout WU-L1: no `Managed` chip (the chip reads `OpenCode`), ✎ after the name and beside `Model`, `Usage` as one fact with a bar per window, `Open conversation` and `Commands` at the foot, no `History` button and no `Delivery · Active`. Card is shorter than the base. |
| phone-390 / member-card-worker | Same rules in the sheet; ✎ boxes are 44 px, the foot buttons fill the width, windows wrap whole. |
| phone-390 / member-card-historical | **Page rules:** ✎ `Edit details` after the name (WU-4), no presence word, `Offline · last seen` line and the session note under the facts (WU-L1/WU-3). |
| phone-390 / member-card-human-long | **Page rules, ruling (a) (Alice 2026-11-18):** only the ✎ `Edit details` is added, after the name's last word; the long name still wraps in full. |
| phone-390 / member-menu | **Page rules:** the four groups of WU-L3 with separators (Open, Run, Room, Remove); `Change model`, `Change auto-compact limit`, `Edit details` and the role items are gone; Stop current task precedes Stop (WU-11). |
| desktop-1440 and phone-390 / worker-panel-conversation | **New scene (WU-L2, WU-13 to WU-17):** two tabs, `Asked` blocks, one name label per turn, a closed `Used 6 tools (1 failed)` group, an open `Used 2 tools` group with its rows and round chevrons, the idle status line. The desktop panel is a 560 px side sheet, the phone panel full screen. |
| desktop-1440 and phone-390 / worker-panel-commands | **New scene (WU-L2, WU-8):** Commands tab selected, three `· Done` lines newest first, no status line. |


## AT-323 CARDPOLISH

C-1 retakes at product `e5747d0a` and combined F-1/P2 fix `7d98c7b8`, using the pinned Playwright container at desktop 1440×900 and touch phone 390×844. Every reference was viewed by eye against CP-1–11; dark/light contact sheets and desktop/phone exploration were also reviewed. The frontend CSS is identical between those product heads.

The 38 first-run mismatches use the stable actual PNG emitted by the unchanged screenshot assertion. Required references that passed within tolerance, plus the new popup, use captures of that same settled assertion state retained by the catalog (also when a missing reference cannot be written through the runner's read-only mount). No compositing or tolerance change. Missing-popup-reference EROFS errors are setup evidence, not product failures. First failures remain under `logs/cardpolish/stage1-e5747d0a`; `reference-manifest.json` records source paths, product heads, classification and SHA-256 per PNG.

Exact-main control (`7b475c83`, identical tester overlay) passes all 17 selected desktop foreground scenes. A pixel comparison of each candidate/control image outside the roster (x<1058) is exactly zero: `outside-roster-comparison.json`. Small older-reference sidebar/foreground differences are inherited from main, not this change; no candidate-only foreground change is accepted. The first candidate/control jobs were externally interrupted during report assembly and are excluded from pass claims; their captures and interruption manifests are retained.

| Dark key | Classification and visual review |
|---|---|
| desktop-1440 / composer-urgent | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / dialog-add-agent | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / dialog-add-existing | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / dialog-change-model | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / dialog-dismiss-member | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / dialog-image-viewer | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / dialog-remove-worker | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / emoji-picker | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / human-status-popover | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / member-card-historical | **Viewed:** CP-1–2: aligned historical identity and removed details pencil; retained activity and last-session notice. |
| desktop-1440 / member-card-human-long | **Viewed:** CP-1–2: long person name wraps beside aligned avatar, details pencil removed; CP-8 header gauge and shifted roster. |
| desktop-1440 / member-card-worker | **Viewed:** CP-1–4: aligned 40 px identity, status/app under name, value controls and default text, one Conversation footer; CP-8 header gauge replaces the roster Usage block. |
| desktop-1440 / member-menu | **Viewed:** CP-6: grouped/reordered actions, Edit details and independent role action; moves absent on desktop. CP-8 roster Usage block replaced by header gauge. |
| desktop-1440 / question-detail | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / recipient-picker | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / room-eight-recipients | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / room-for-you | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / room-global | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / room-image-attachment | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / room-long-channel | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / room-long-message | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / room-mentions | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / room-message-actions | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / room-questions | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / room-receipts-popover | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / room-reply-chain | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / room-urgent-and-low | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / roster | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / search-results | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / state-disconnected | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| desktop-1440 / usage-popover | **Viewed:** New CP-8 surface: header gauge opens Usage with the existing two stale windows, percentages, freshness text and mini-bars; phone popup stays within viewport. |
| desktop-1440 / worker-panel-commands | **Viewed:** CP-4/CP-9: Actions replaces Commands; integrated title/tabs and selected underline; same three Done commands and no conversation status bar. |
| desktop-1440 / worker-panel-conversation | **Viewed:** CP-4, CP-9–11/CP-L5: integrated title/tabs and Actions text, selected underline at header bottom, prompt-time dividers, rounded muted requests without Asked, plain replies without name labels, preserved open/closed tool groups, muted bordered status bar with dot. |
| phone-390 / dialog-change-model | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| phone-390 / dialog-dismiss-member | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| phone-390 / dialog-remove-worker | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| phone-390 / member-card-historical | **Viewed:** CP-1–2: aligned historical identity and removed details pencil; retained activity and last-session notice. CP-8 background roster shift where visible. |
| phone-390 / member-card-human-long | **Viewed:** CP-1–2: long person name wraps beside aligned avatar, details pencil removed; CP-8 header gauge and shifted roster. |
| phone-390 / member-card-worker | **Viewed:** CP-1–4: aligned 40 px identity, status/app under name, value controls and default text, one Conversation footer; CP-8 header gauge replaces the roster Usage block. |
| phone-390 / member-menu | **Viewed:** CP-6: grouped/reordered actions, Edit details and independent role action; moves retained on touch. CP-8 roster Usage block replaced by header gauge. |
| phone-390 / roster | **Viewed:** CP-8 only: Members-header gauge replaces the roster Usage block; roster rows shift upward. Foreground scene content and controls retained. |
| phone-390 / usage-popover | **Viewed:** New CP-8 surface: header gauge opens Usage with the existing two stale windows, percentages, freshness text and mini-bars; phone popup stays within viewport. |
| phone-390 / worker-panel-commands | **Viewed:** CP-4/CP-9: Actions replaces Commands; integrated title/tabs and selected underline; same three Done commands and no conversation status bar. |
| phone-390 / worker-panel-conversation | **Viewed:** CP-4, CP-9–11/CP-L5: integrated title/tabs and Actions text, selected underline at header bottom, prompt-time dividers, rounded muted requests without Asked, plain replies without name labels, preserved open/closed tool groups, muted bordered status bar with dot. |
