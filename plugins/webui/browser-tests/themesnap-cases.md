# THEMESNAP tester cases

Changelog: 2026-11-05 — first tester-first cases.

Base main2ff19695. Desktop1280×900, phone320×568. Real server and committed shipping assets. Six passive test probes clone actual markup from the committed real ui-primitives gallery; they are appended inside the real Settings dialog. No custom styles or synthetic theme handler. Actual Theme/Accent radio changes exercise application preference hooks. System changes use the browser color-scheme emulator. Every first-frame reading is attached beside the same element's settled colors.

A-1: Light→Dark, Dark→Light, System emulated light→dark and dark→light. MutationObserver on root attributes or matchMedia change arms one requestAnimationFrame before the action; each variant color/background must equal its settled value.
A-2: Teal→Rose→Blue→Teal in Light and Dark, same first-frame oracle.
A-3: Hover and press an outline button in both themes; background/color transitions remain120ms. The probes' actual shipped classes/attributes are unchanged.
A-4: Existing ui-primitives.spec.ts primitives are keyboard accessible in light and dark remains byte-identical, serial and sharded at final candidate. Existing Settings Appearance regressions run once there.
A-5: Developer-owned unit proof; tester never edits those files.

Run run-themesnap.py with exact --head, private --binaries embedding committed assets, new --scratch, --evidence, maintained --node-modules. Reports give every case wall cost; supervisor records machine hold and resource samples. No retries or endpoint-tolerance relaxation.
