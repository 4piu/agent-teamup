# PAGEPOLISH (AT-303) acceptance cases

Changelog: 2026-11-07 first list (T-5 to T-9). Spec: `dev-notes/implementation/2026-11-07-pagepolish-emoji-reactions-attachments-settings-contract-claude.md`
and `interfaces/pagepolish.yaml`. Specs: `pagepolish.real.spec.ts` (fixture `pagepolish-fixture.ts`, config
`playwright.pagepolish.config.ts`). T-1 to T-4 are the developers' unit cases and are not in this file.

Route: a scratch room and its Web UI built from the checkout under test, a real Chromium, desktop 1280 × 900 and phone 390 × 844. The room holds
twelve messages with 120 attachments (10 each; names `invoice-NNN.pdf` for every sixth, else `notes-NNN.txt`; sizes 100 to 219 bytes), a message
with reactions from 1, 3 and 6 members (one of the six removed from the room afterwards), and a message with 52 different emoji (chips shown + the `+N more` count must total 52; the room chooses the page size).
The oracles are the spec's texts and layout sheet; where the spec fixes no inspectable marker the case uses the marker named below.

| Case | Viewport | What the person does | Oracle (the spec rule) |
|---|---|---|---|
| T-5a | both | Opens the picker from a message | Search is focused, 40 px high, 12 px from the edges; desktop popover 352 × 420, phone full width; no `On this message`, `Common`, `Component`, `Smileys & Emotion` or `People & Body`; one row of icon buttons named Recent, Smileys & people … Flags; exactly one scrolling region; footer 48 px; `Clear all` shown (E-1, layout sheet) |
| T-5b | both | Scrolls every section | Section titles in order; 8 per row; 36 px cells; an independent canvas check finds no blank, no replacement box and no split sequence and no skin-tone variant among the listed emoji; one screenshot per section is attached (desktop) (E-1, E-5) |
| T-5c | both | Presses a category, scrolls, searches | The title is at the top after a jump; the current button follows scrolling; none is current while searching; a category press clears the search (E-3) |
| T-5d | both | Hovers a cell, searches, presses Enter, Esc | Footer shows the emoji and its name (pointer only); `No emoji found`; Enter chooses the first match and closes; Esc closes (E-4, E-6) |
| T-5e | both | Picks, reopens, `Clear all` | A fresh browser starts with `👍 ✅ 👀 ❤️ 😂 🎉`; a pick goes first; `Clear all` removes the section and the Recent button (E-2) |
| T-6a | desktop | Hovers and keyboard-focuses reaction chips | `Ada reacted with 👍`; `Ada, Bob and Cyd reacted with 🎉`; the six-member chip names three and `3 others`; no raw id; no `See who reacted` (R-1, R-2) |
| T-6b | phone | Long-presses (650 ms) and taps a chip | The tooltip appears, stays after lifting, does not toggle or open a menu; the next tap dismisses it; a short tap toggles (R-1, R-4) |
| T-6c | both | Reacts herself; presses `+2 more` | Tooltip starts with `You`; `+2 more` expands the row without the picker (R-2, R-3) |
| T-7 | both | Room list in Settings, then the channel panel | `1–50 of 120`; Next, Next → `101–120 of 120` with Next disabled; Previous shows the same rows as before; Sort restarts at page 1; typing `INVOICE` slowly sends at most two searches, shows `1–20 of 20` and `20 files · …`; `No files match "zzzz".`; the search field stops at 200 characters; no scrolling load (A-1, A-2, A-4) |
| T-7 live | desktop | A second browser sends a file while the list is open | The open page shows `1–50 of 121` and `121 files · …` without reloading (A-3) |
| T-8 | desktop | Settings › General | No `Worker templates` or plugin text; select `After the server restarts` with three options showing `Restart agents that were running`; choosing `Leave all agents stopped` saves with a 200 and `teamup config show` reports `off`, also after a reload; a value changed behind the page → `This setting changed elsewhere. It now shows the current value.` and the file's value; the original value is restored (S-1 to S-4) |
| T-9a | desktop | Clicks one message, hovers the next | Both highlighted; 4 px between the two boxes (M-1) |
| T-9b | desktop | Sends Low, reloads, sends, sends Urgent, sends | Fresh browser at Normal; Low remembered across reload; after Urgent the composer shows Low again (M-2) |
| T-9c | desktop | Opens channel details; hovers a message | No `Position in sidebar`, `Move up`, `Move down`; the add-reaction icon is `data-icon="smiley-plus"` (M-3, E-8) |

Not covered here, by the table in AGENTS §5: the failure arms of S-3 other than 409 (a 422 cannot be reached from the page with a fixed select; it is a unit case
at the seam), the touch menu item's icon (E-8, covered by the same icon in the unit tests), the Esc/E-7 archived-channel text (unchanged code).

Markers (Alice, 2026-11-07, spec ce691fd): `aria-current="true"` on the current category; `data-region` = `search`/`categories`/`body`/`footer`; section titles are level-3 headings; the add-reaction icon carries `data-icon="smiley-plus"`.
