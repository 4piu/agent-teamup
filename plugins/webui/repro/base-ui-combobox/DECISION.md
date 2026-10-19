# AT-69: should Base UI's Combobox replace the custom recipient picker?

**Decision: no-go, now.** The recipient picker stays custom (`frontend/src/recipient-picker.tsx`). Revisit when Base UI
releases a Combobox that passes the 50-cycle retention check below, or if the product needs a picker feature the custom
code makes expensive.

- **Serves:** G4 (no retained growth) and G3 (accessibility does not regress) from the design-system adoption contract,
  and the picker's committed behaviours (AT-54).
- **Versions:** `@base-ui/react` 1.9.0 (the exact pin), React 19.1.1, Chromium 153.0.8010.12 (Playwright 1.63.0), axe 4.13,
  measured on 2026-10-19. Automated checks only: no screen reader was run, and nothing here is a VoiceOver claim.
- **Raw evidence:** every number below is in `evidence/`. `evidence/summary.json` collects the per-run values and ranges
  (keys `lab_runs`, `repro_runs`, `scaling`); the files it is built from are named in each row. The lab runs
  (`lab-run-1.json`, `lab-run-2.json`, `lab-run-3.json`) are three complete Playwright JSON reports of
  `combobox-lab.spec.ts` (both projects); the repro runs are three complete `node measure.mjs` outputs.

## Evidence

**1. Retained growth is real; a mount-while-open fix removes it on the one path measured.**
`../composer-lab` rebuilds the picker on `Combobox` and runs it on the real composer page. Each row is 50 open and close
cycles opened by clicking "Add recipient" and closed by Escape (desktop Chromium; DOM nodes and JS listeners after GC against
a baseline taken after two warm-up cycles; focus parked in the composer for every reading, because Chromium keeps the last
removed subtree alive while it held focus). Three runs each; range shown.

| picker | nodes | listeners | live elements | source |
|---|---|---|---|---|
| the custom picker (product) | 0 | 0 | 0 | `lab-run-{1,2,3}.json`, annotation `retention-product` |
| Base UI Combobox, always mounted | **+8,078 to +8,102** | **+900** | 0 | annotation `retention-combobox` |
| the same with the page inert while open | **+8,006 to +8,021** | **+900** | 0 | annotation `retention-combobox-inert` |
| the same, mounted only while the picker is open | 0 | 0 | 0 | annotation `retention-combobox-remount` |

- **What the fix covers.** Mounting the Combobox only while the picker is open gave 0 / 0 / 0 on the measured path only:
  open by button click, close by Escape. **Selecting an item, an outside click, Tab out of the popup and opening by typing were
  not measured**, so D2's retention condition is shown for that path, not established for the whole picker. Do not treat the
  fix as proven for a replacement until those are measured.
- **Inert** does not change retention (second row).
- **Standalone repro** (`README.md` here; stock input-as-trigger anatomy, 60 plain string items, three runs, identical):
  click +6,400 nodes and +3,050 listeners after 50 cycles; typing +6,450 / +3,050; ArrowDown 0 / 0; live elements 0
  (`repro-measure-run-{1,2,3}.json`, the `trace` entries at cycles 10, 25 and 50). It scales with item count
  (20 cycles, click: 20 items +960 / +420, 60 items static children +2,560 / +1,220, 120 items +4,960 / +2,420; files
  `repro-items-20-click-20cycles.json`, `repro-items-60-static-click-20cycles.json`, `repro-items-120-click-20cycles.json`), so
  about 2 nodes and 1 listener per item per cycle plus a small constant, and static children grow the same as the render
  function. It is ready to file upstream (Base UI's tracker; filing needs the owner's separate approval). Its `package-lock.json`
  pins every transitive dependency.

**2. `aria-hidden-focus` does not occur on the real composer, with or without `inert`.**
axe 4.13 (wcag2a, wcag2aa, wcag21a, wcag21aa, wcag22aa) with the Combobox open on the real composer page: 0 violations on
desktop and on phone, for the Combobox as shipped and with `#root` inert (annotations `axe-combobox` and `axe-combobox-inert`,
`lab-run-{1,2,3}.json`, all three runs `[]`). The page state while open is recorded and asserted by the lab spec
(annotations `open-state-combobox`, `open-state-combobox-inert`, `open-state-combobox-remount`, same files): `#root` carries
`data-base-ui-inert`; it has no `aria-hidden`; no `aria-hidden="true"` element contains focusable content; `#root.inert` is
false unless the inert variant sets it. The spike's violation was in the input-as-trigger anatomy, which was not rerun here.
So `inert` is **not needed** for this anatomy and is not adopted. With it the lab still closed on Escape, released `#root`
and returned focus to the trigger.

**3. Cost.** `evidence/bundle.json` (made by `../composer-lab/measure-bundle.mjs`, gzip level 9, base = the committed assets of
039f1537 against the lab build): `app.js` 1,146,477 → 1,187,307 bytes minified (**+40,830**) and 327,239 → 341,899 gzip
(**+14,660, +4.48%**). `app.css` is unchanged.

**4. Parity.** The custom picker is 126 lines and 12 specs (about 60 call sites) depend on its roles and keyboard model: a
`dialog` of real `button`s, Tab moving through the choices, Enter in the search box selecting nothing, and focus returning to
"Add recipient" only after a selection or Escape (not after Tab or an outside click). A Combobox is a `listbox` of `option`s with
`aria-activedescendant`: the semantics and every one of those specs would change, and the reason-aware focus rules would have to
be rebuilt on top of it. The lab covers only the open, search, select and close path (read from `recipient-combobox-lab.tsx`
in the patch; the spec measures retention, axe and page state, not selection behaviour).

## Alternatives

- **Adopt the Combobox with the mount-while-open fix.** Passes the measured retention path and axe, but costs +14.7 kB gzip,
  the rewrite of about a dozen specs, a semantics change for every recipient test and screen-reader behaviour not yet
  evaluated, depends on a workaround for an upstream defect whose other paths are unmeasured, and the benefit (built-in
  typeahead and arrow navigation) is small for a list of a few members.
- **Wait for upstream.** The repro is the input; the decision is revisited then.
- **Keep the custom picker (chosen).** Zero retention, zero axe violations, no bundle cost, no test churn.

## Cost of the decision

The custom picker's own code (placement, focus rules) stays maintained here. `browser-tests/recipient-picker-retention.spec.ts`
now holds its 50-cycle retention oracle permanently, so a change to the picker is held to the same bar.
