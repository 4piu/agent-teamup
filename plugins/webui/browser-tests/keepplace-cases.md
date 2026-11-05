# KEEPPLACE acceptance cases

Changelog: 2026-11-05 — A-2 case text follows the frozen P-9 preview-link ruling.
2026-11-05 — tester-first cases, P-9 document-order ruling applied.

Base: main 2ff19695a0317d67cc467913b30d8caaf87d76cb. Real server and committed shipping assets; desktop 1280×900 and phone 320×568. Only controlled HTTP refusals and delayed responses use Playwright routing.

A-1: Three actual enrolled peers. Remove middle, last, only pill with Enter; before every action derive P-9's document-order fallback from the nearest region. First painted frame must never hold body focus.
A-2: Upload two real files; remove first chip with Enter. The pre-action P-9 document-order element (the remaining chip's preview link) owns focus. No hard-coded Remove-button target.
A-3a: Refuse channel-settings save, dismiss shared notice with Enter; pre-action P-9 fallback owns focus.
A-3b: Refuse Mentions load; Retry succeeds and removes notice; pre-action fallback owns focus.
A-4: Open old search result in an 85-message real history. Hold newer-page response; pane borrows focus while disabled, button regains it when reenabled, pane retains it on final removal.
A-5: Send an actual addressed message via Send keyboard activation; named target restores composer textbox.
A-6: Hold trusted-browser rename Save, then return a realistic refusal. Dialog borrows focus while disabled; reenabled Save regains focus; next Tab stays trapped.
A-7: Original keyboard.spec.ts and dialog focus cases remain unchanged and run as regressions at final candidate, alongside composer/attachments/notices suites.
A-8: Developer-owned unit proof; no tester edits to product unit paths.

Run: python3 plugins/webui/browser-tests/run-keepplace.py --head <exact-main-or-candidate> --binaries <private-committed-asset-binaries> --scratch <new-private-root> --evidence <new-evidence-root> --node-modules /home/foo/Documents/Project/agent-teamup/plugins/webui/node_modules

Manifest records exact source/head, per-case durations, runner machine hold, resource samples and cleanup receipts. First failures retained; fixture corrections rerun only affected cases.
