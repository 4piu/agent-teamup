AT-365 B-1 — styling acceptance on c2d57a247, base c52549b6e.

- Settings: General, Room, Access, Attachments, Plugins and Diagnostics; existing preference, grouped-row, keyboard, reload and error cases. ST-1 section titles are 14px; ST-4 row height follows measured content plus 12px top/bottom, including borders. All other geometry checks stay strict.
- Attachments: room and channel lists page forward/back, retain rows, search, sort through checked choices and recover from errors. Names now Previous page / Next page / Sort: <current>.
- Sidebar: channel row geometry, hover/actions and pointer/keyboard/touch ordering.
- Image viewer: open from messages and room/channel lists, zoom/pan/Fit to screen, 8px overlay blur, focus return and accessibility.
- Member details: profile edits, counters and picture validation; no removed Picture note assertion remains.
- Bounds at 1440/900/390 (both themes) and axe at 1440/390 (both themes, violet/amber) on room-global, room-long-channel, all six Settings tabs, member cards (worker/historical/human), channel details and image viewer.

Styling path: no new behaviour-failure control or pixel comparison gate. This batch updates the existing cases made stale by the frozen rules. Existing field-level Reload recovery buttons keep their old name.

Method corrections, with original evidence retained:
- ST-5 input-centre clicks assert the hit belongs to the same input/label before a real pointer/touch, then assert checked state. Four original candidate-only input failures pass; main controls pass.
- ST-12 busy Reload is disabled Reload settings with visible spinner, preserving draft/result oracles.
- Explicitly dismiss the new sort radio menu with Escape and assert closure before list actions; centre row actions below the sticky header.
- Desktop member actions first hover their row, per AT-369; original direct-click failures reproduced on exact main. Member details now has direct bounds and axe checks in light/dark as well as existing validation.
- Existing Settings preference actions use the same strict own-label method; no force clicks, synthetic input changes, or weaker state assertions.
