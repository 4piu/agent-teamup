# W-1/W-2 polish cases

## Changelog

- 2026-10-29: delivery follow-up `msg_20gr21kpkeee6m8d0je9ep6ptc`: add real self-run agent Idle/Working/Waiting preservation checks before disconnect and offline assertions.

- 2026-10-29: align P-1 to amber channel-conflict Alert at dev-notes `13357cb`; align P-5 to preserved non-presence badge words and a real offline agent at `2a348ad`. Prior red-refusal and empty-human-badge oracles are superseded.

- 2026-10-29: add frozen P-1..P-5 real-room browser cases at `ec0eae68`; correct channel-width and real human observer fixtures after preserving first setup failures.

Authority: P7 contract polish table, dev-notes `13357cba3ea859c64fef3861eec8bd2efeecadee` (P-1), `2a348ad9992c9d086e7fbf6dbdf7899c98117f97` (P-5), and original freeze `1239aab`, rows P-1..P-5 and R-3/R-4/R-5/R-15. Interface: `protocol/p7-w1-w2.yaml`. Tester branch: `test-W1W2-polish`. Product base: `ec0eae68`.

Every case uses a freshly initialized real core, real Web UI launcher, paired browser and independent operator with `attach_human:false`. No model, live-room data or mock server. Viewports are 1280×900 and 390×844; P-2 runs at 1280 only. Cases have zero retries and stop after the first hard assertion; geometry and cross-tab checks collect independent soft assertion failures. All ordinary read/setup assertions have a 3 s bound and the whole case a 120 s bound. Commands are normal priority, with no delivery deadline or configured application delay. Browser traces, screenshots, binary/asset hashes, real room IDs and verified cleanup records accompany the run.

| Case | Inputs, actor and route | Pass oracle | Earliest result / deadline |
|---|---|---|---|
| P-1 (both widths) | Operator edits display_name locally; second writer uses real CLI config set; a real channel metadata PATCH conflicts with a dirty browser description to produce the named channel Alert warning | Kept draft plus exact R-4 text, inside an Alert with warning tone, whose computed ink equals the real channel conflict Alert's computed ink | After config.changed and actual channel conflict / 3 s each |
| P-2 (1280 only) | Paired human opens own status popover | Label text has exactly one line rectangle, vertically overlaps minutes control, and precedes it horizontally | After popover is visible / 3 s |
| P-3 (both widths) | Operator opens Settings Room instructions then existing channel's Edit channel | Room textarea matches the control column capped at the existing standard input max-width; channel textarea matches its Description control, within 1 CSS px | After editor is visible / 3 s |
| P-4 (both widths) | Operator invokes real page Reload with unchanged, applied and invalid disk configurations; visits every exposed Settings tab | Actual outcome matches setup; exact result appears inside Settings header on every tab, remains at 9 s and clears by 11.5 s; next Reload is exercised for all three outcomes | Response / 3 s, then specified 10 s lifetime |
| P-5 (both widths) | Real independent-operator snapshot exposes the human as another roster member; real attached-human lease precedes snapshots; model-free agent enrolls, attaches and closes its real session; GET /v1/members verifies offline and last_seen | Human Available/Busy/Away badge words persist, Online appears once in its detail line; real agent Idle/Working/Waiting badge words persist while online; after disconnect, real offline agent has Offline once in its last-seen detail line and an empty badge with one dot | Real member online and visible / 3 s |

P-5 uses a credential bridge for the real snapshot only: it changes neither response fields nor member data. The ordinary browser caller is the human and the roster excludes self; the independent operator is the eligible observer. P-5 now establishes both online human status and offline agent/last-seen through real sessions; no synthetic presence response is used. The earlier empty-human-badge oracle is superseded by the clarified contract. These nine cases are slice regression coverage, not a full W1/W2 acceptance verdict or install smoke. Developer captures in both themes are a separate assignment.

Run from `plugins/webui`: `node node_modules/@playwright/test/cli.js test --config browser-tests/playwright.w1w2-polish.config.ts`. Supply the existing W6 real fixture's isolated binary, scratch and evidence environment variables; set `TEAMUP_W1W2_OUTPUT_DIR` outside the checkout. The recorded runner in `teamup-work/logs/P7/W1W2-polish/tester/run.py` additionally hides the user home, provides private `/tmp` and `/dev/shm`, records command/environment and selects an unused mock port (no mock listener is started).

Cleanup: each case closes its operator, stops its exact launcher process and room, checks room reachability, removes the scratch room/home, and saves an external cleanup record. Tester worktree and branch remain until landing; logs remain until install smoke under the delivery PM's cleanup policy.
