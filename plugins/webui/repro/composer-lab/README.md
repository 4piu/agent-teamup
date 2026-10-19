# The recipient picker rebuilt on Base UI's Combobox, on the real composer page (AT-69 lab)

`composer-lab.patch` adds a lab, not a product: `frontend/src/recipient-combobox-lab.tsx` is the recipient picker
rebuilt on Base UI 1.9.0's `Combobox` with the same props, `app.tsx` uses it when the page address carries
`?combobox-lab=…`, and `browser-tests/combobox-lab.spec.ts` measures it. It is kept as a patch so the 14.7 kB (gzip)
of Combobox code never reaches the product bundle (`measure-bundle.mjs` makes the figure in
`../base-ui-combobox/evidence/bundle.json`).

| `?combobox-lab=` | what it is |
|---|---|
| `combobox` | the Combobox as it ships (always mounted, opened by the "Add recipient" button) |
| `combobox-inert` | the same, with `#root` inert while it is open |
| `combobox-remount` | the same, mounted only while the picker is open |

```sh
git apply plugins/webui/repro/composer-lab/composer-lab.patch      # from the repository root
cd plugins/webui && npm run build
npx playwright test browser-tests/combobox-lab.spec.ts
# put the tree back:
git checkout -- frontend/src/app.tsx assets && rm frontend/src/recipient-combobox-lab.tsx browser-tests/combobox-lab.spec.ts
```

Results are in `../base-ui-combobox/DECISION.md`.

The spec records, per project and variant, the 50-cycle retention (`retention-*`), the axe result (`axe-*`) and the page
state while the picker is open (`open-state-*`) as test annotations; `../base-ui-combobox/evidence/` holds three complete
reports and `summary.json`. Run the spec from a temporary copy of the tree, as the evidence was.
