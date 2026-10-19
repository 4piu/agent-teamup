# The recipient picker rebuilt on Base UI's Combobox, on the real composer page (AT-69 lab)

`composer-lab.patch` adds a lab, not a product: `frontend/src/recipient-combobox-lab.tsx` is the recipient picker
rebuilt on Base UI 1.9.0's `Combobox` with the same props, `app.tsx` uses it when the page address carries
`?combobox-lab=…`, and `browser-tests/combobox-lab.spec.ts` measures it. It is kept as a patch so the 14 kB (gzip)
of Combobox code never reaches the product bundle.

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
