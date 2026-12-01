# AT-409 virtual conversation cases

- A-1 / rule 1 — Open a 300-message conversation at 1440, 900 and 390 px. The list keeps `data-window-count="300"`, the scroll height represents all 300 messages, and the page contains no more mounted rows than the visible rows plus five above and five below.
- A-3 / rule 2 — From mid-history, load two older pages in succession, then use scroll-to-load for another older page after the window has reached 300 and must trim its newer end. In Chromium and WebKit, the first visible row stays the same and its top changes by at most 1 px on the first painted frame and after layout settles.
- A-4 / rules 2 and 6 — While reading mid-history, let an image in a mounted row above the view decode and grow, then change the panel width. The same first visible row remains within 1 px on the first painted frame and after settling for each change.
- A-5 / rules 3 and 8 — Enter a channel whose first unread message is 200 rows above the initially mounted range. The target is absent before navigation, then mounts, is placed and focused with the unchanged unread marker and Seen behaviour.
- A-6 / rules 3 and 8 — Open a search, attachment, mail, reply or question result whose message is outside the mounted range. The target mounts, is placed in the view and focused/highlighted exactly as the existing jump cases require; a failed open keeps the current window.
- A-7 / rule 4 — Scroll through unread history whose crossed rows include unmounted rows. The unread count and Seen requests match the full loaded window, not only the mounted DOM rows; the existing 10.3 cases remain strict.
- A-8 / rule 5 — Focus an action in a message-row menu and scroll the row beyond the mounted range. The menu closes and focus moves to `#message-scroller` without scrolling it again.
- A-9 / rule 5 — Choose a question answer and type free text, scroll that message out of the mounted range, then return. The choice and text are restored from `QuestionStore` and nothing has submitted.
- A-10 / rule 7 — In Chromium press Ctrl+F, and in WebKit press Meta+F, once from the conversation and once from the composer. Teamup search opens and its field is focused. Pressing the same chord inside a modal dialog does nothing. The `/` shortcut remains covered by the existing keyboard cases.
- A-11 / rule 8 — At the latest message, receive 20 live messages. The view follows the newest row and never offers Jump to latest, as in the existing MB-10 cases.

Existing conversation cases that used mounted row count as loaded-window count now read `data-window-count`; cases that compared whole-window IDs now compare the window count and only make DOM claims about mounted/visible rows. Existing short conversations, personal views and direct rows already inside the mounted range keep their current oracles.

## Existing cases made stale

- `history-autoload.spec.ts` — initial, automatic, manual, keyboard, touch, storage-failure, paging-failure and accessible-error cases used the number of mounted rows as the loaded-window size.
- `shell.spec.ts` — scrolled-up resize and arrival cases chose fixed mounted-row indexes; Load older and the post-page live-arrival case counted the whole window in the DOM.
- `composer-sizing.spec.ts` — the scrolled-up composer-growth case chose a fixed mounted-row index.
- `unread-navigation.spec.ts` — setup, held paging, failed cross-channel navigation and delayed-inbox cases counted or compared every loaded row in the DOM.
- `keyboard.spec.ts` — the landscape unread case expected its offscreen target, divider and passive arrival to remain mounted before navigation.
- `jumpto-cross-channel.spec.ts` — every A-4c origin counted its initial loaded window in the DOM.
- `connection-retry.spec.ts` — both C-3 replay arms compared the complete loaded window through mounted row IDs.
- `pagescale.spec.ts` and `pagescale-soak.spec.ts` — A-2 through A-6 used mounted-row counts as the bounded-window fill.
- `pagepaths.spec.ts` — A-1, A-2 and A-5 used mounted-row counts for the loaded-window bound or page-arrival proof.
- `jumpto.spec.ts` — A-1 and A-2 used mounted IDs and counts as the whole retained window.
- `readscroll.real.spec.ts` — A-5's bound and the A-4/A-5 latest-page delta treated all 100 loaded messages as mounted.
- `at399-input-keeps-up.spec.ts` — both reference fixtures expected all 100 messages and all 25 attachment grids to be mounted.

The existing navigation, unread/Seen, latest-follow, `/` shortcut and question behaviour cases remain the A-5, A-6, A-7 and A-11 behavioural oracles after these setup and DOM-scope corrections.
