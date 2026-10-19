# AT-69: should Base UI's Combobox replace the custom recipient picker?

**Decision: no-go, now.** The recipient picker stays custom (`frontend/src/recipient-picker.tsx`). Revisit when Base UI
releases a Combobox that passes the 50-cycle retention check in `retention` below, or if the product needs a
picker feature the custom code makes expensive.

- **Serves:** G4 (no retained growth) and G3 (accessibility does not regress) from the design-system adoption contract,
  and the picker's committed behaviours (AT-54).
- **Date and versions:** 2026-10-19; `@base-ui/react` 1.9.0 (the exact pin), React 19.1.1, Chromium 153.0.8010.12 (Playwright 1.63.0).
  Automated checks only: no screen reader was run, and nothing here is a VoiceOver claim.

## Evidence

**1. Retained growth is real, and a usage fix exists for the picker's anatomy.**
`composer-lab` (`../composer-lab/README.md`) rebuilds the picker on `Combobox` and runs it on the real composer page.
50 open and close cycles, DOM nodes and JS listeners after GC against a baseline taken before the first cycle
(focus parked in the composer for every reading, because Chromium keeps the last removed subtree alive while it held focus):

| picker | nodes | listeners | live elements |
|---|---|---|---|
| the custom picker (product) | 0 | 0 | 0 |
| Base UI Combobox, always mounted | **+8,069 to +8,090** | **+900** | 0 |
| the same with the page inert while open | **+8,006 to +8,009** | **+900** | 0 |
| the same, mounted only while the picker is open | 0 | 0 | 0 |

Mounting the Combobox only while the picker is open removes the growth completely. So D2's first condition
(a usage fix shown with the 50-cycle oracle) **is met for this anatomy** (the search box inside the popup, opened by an
external button). It does not apply to the stock input-as-trigger anatomy, whose `Root` cannot be unmounted while closed:
the standalone repro (`README.md` here) grows by 6,400 nodes and 3,050 listeners over 50 cycles when opened by click or by typing,
with 60 items (about 2 nodes and 1 listener per item per cycle), and not at all when opened with ArrowDown.
It is ready to file upstream (Base UI's tracker; filing needs the owner's separate approval, as the adoption contract says).

**2. `aria-hidden-focus` does not occur on the real composer, with or without `inert`.**
axe 4.13 with the wcag2a, wcag2aa, wcag21a, wcag21aa and wcag22aa tags, the Combobox open on the real composer page,
desktop and phone: 0 violations as it ships, and 0 violations with `#root` inert. Base UI 1.9.0 marks the rest of the
page with `data-base-ui-inert` (no `aria-hidden`, no `inert`) in this anatomy. The spike's violation
was in the input-as-trigger anatomy. `inert` therefore **is not needed** and is not adopted. With it the
behaviours still held in the lab: Escape closes, `#root` is released, and focus returns to the trigger.

**3. Cost.** The Combobox adds 40,830 bytes minified and 14,252 bytes gzip to `app.js` (1,146,477 → 1,187,307; 328,275 → 342,527;
+4.3% gzip), measured with the lab build against this base. `app.css` is unchanged.

**4. Parity.** The custom picker is 126 lines and 12 specs (about 60 call sites) depend on its roles and keyboard
model: a `dialog` of real `button`s, Tab moving through the choices, Enter in the search box selecting nothing, and focus
returning to "Add recipient" only after a selection or Escape (not after Tab or an outside click). A Combobox is a `listbox` of
`option`s with `aria-activedescendant`: the semantics and every one of those specs would change, and the reason-aware focus
rules would have to be rebuilt on top of it. The lab covers only the basic open, search, select and close path.

## Alternatives

- **Adopt the Combobox with the remount fix.** Passes retention and axe, but costs +14 kB gzip, the rewrite of about a dozen
  specs, a semantics change for every recipient test and screen-reader behaviour not yet evaluated, and depends on a usage
  workaround for an upstream defect. The benefit (built-in typeahead and arrow navigation) is small for a list of a few members.
- **Wait for upstream.** The repro is the input; the decision is revisited then.
- **Keep the custom picker (chosen).** Zero retention, zero axe violations, no bundle cost, no test churn.

## Cost of the decision

The custom picker's own code (placement, focus rules) stays maintained here. `recipient-picker-retention.spec.ts` now holds its 50-cycle
retention oracle permanently, so a change to the picker is held to the same bar.
