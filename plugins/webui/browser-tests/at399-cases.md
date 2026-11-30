# AT-399 browser cases

- **A-1 — typing keeps up.** In Chromium at 1440 × 900, open the 18-member reference room with 100 rendered messages, at least 20 of them carrying attachments, and the Members panel visible. Type 100 characters in the message box. Record every input-to-next-paint duration and the longest browser long task. The median is at most 16 ms, p95 is at most 25 ms, and no task is over 50 ms.
- **A-2 — both dividers keep up.** In the same settled reference room, drag the Channels divider through 100 separately painted moves, then do the same for the Members divider. For each divider, record every pointer-move-to-next-paint duration and the longest browser long task. The median is at most 16 ms, p95 is at most 25 ms, and no task is over 50 ms. Every painted move updates the divider and panel width, no width is saved while the pointer is held, and that divider's width is saved exactly once when the pointer is released.
- **A-3 — unchanged behaviour.** At the reviewed candidate, run the existing composer, attachment, Members-panel, usage-gauge and divider cases, with layout-bounds coverage for the screens they exercise.

