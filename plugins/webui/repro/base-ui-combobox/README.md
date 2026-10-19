# Base UI Combobox keeps every item's DOM after each open/close (1.9.0)

A Base UI `Combobox` opened by a pointer click or by typing leaves its items' DOM nodes and one event
listener per item referenced after it closes, once per cycle. Opening with ArrowDown does not.
The live document is unaffected (its element count is constant), so what grows is **detached** nodes
that something still references; they survive an idle wait and forced garbage collection.

- `@base-ui/react` **1.9.0**, React 19.1.1, Chromium 153 (Playwright 1.63.0). Nothing else is installed.
- Reproduces with the stock anatomy (`Root` + `Input` + `Portal` + `Positioner` + `Popup` + `List` + `Item`),
  string items, no groups, no custom item component and no controlled state: see `src/main.tsx` (30 lines).

## Run it

```sh
npm ci                                # package-lock.json pins every transitive dependency
npx playwright install chromium
npm run measure                       # click, type and arrowdown, 50 cycles each
QUERY="?items=120" VARIANTS=click CYCLES=20 npm run measure
QUERY="?items=60&static=1" VARIANTS=click CYCLES=20 npm run measure   # static children, not a render function
```

`measure.mjs` opens and closes the popup, parks focus on a neutral button (Chromium keeps the last removed
subtree alive while it held focus, which would otherwise look like growth), runs the garbage collector three
times and reads `Memory.getDOMCounters`. It prints the change from a baseline taken after three warm-up cycles.

## Measured (this repository, Chromium 153, 60 items; three identical runs, `evidence/repro-measure-run-{1,2,3}.json`)

| opened by | after 10 cycles (nodes / listeners) | after 25 | after 50 | live elements |
|---|---|---|---|---|
| click | +1,280 / +610 | +3,200 / +1,525 | **+6,400 / +3,050** | 0 |
| typing | +1,290 / +610 | +3,225 / +1,525 | **+6,450 / +3,050** | 0 |
| ArrowDown | 0 / 0 | 0 / 0 | 0 / 0 | 0 |

It scales with the number of items, about 2 nodes and 1 listener per item per cycle plus a small constant
(click, 20 cycles: `evidence/repro-items-{20,120}-click-20cycles.json`; per cycle = the 20-cycle totals / 20, and 60 items from the 50-cycle row):

| items | after 20 cycles (nodes / listeners) | per cycle |
|---|---|---|
| 20 | 960 / 420 | 48 / 21 |
| 60 | 2,560 / 1,220 (static children; the 50-cycle render-function row is 6,400 / 3,050) | 128 / 61 |
| 120 | 4,960 / 2,420 | 248 / 121 |

Static children instead of the render function give the same growth (60 items, 20 cycles: 2,560 nodes,
1,220 listeners, `evidence/repro-items-60-static-click-20cycles.json`), so the render-function collection path is not the cause. Popover and Menu in the same
version show 0 / 0 (see the Web UI's `ui-primitives` spec).

## Suspect (not verified)

`AriaCombobox` keeps the rendered item elements in `listRef.current` (`combobox/root/AriaCombobox.mjs`, passed
to each item through the store context); the array's length is only trimmed when the filtered values change
(`listRef.current.length = flatFilteredValues.length`). A pointer or typing open may leave entries that the next
open does not release. ArrowDown's different path does not.
