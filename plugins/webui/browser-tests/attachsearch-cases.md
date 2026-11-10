# ATTACHSEARCH (AT-165) tester cases

Changelog: 2026-11-11 first list (Theo).

Oracles are the frozen spec's (AS-1 to AS-6, layout sheet) and `interfaces/attachsearch.yaml`.

| Case | Where | What it checks |
|---|---|---|
| A-1 mock arm | `attachsearch.spec.ts`, desktop and phone | `report` finds name matches (removed file included) and a text match; each row's files line has the marked name and a `title` listing all; `resume` marks `Résumé`; `budget pdf` marks the word in the excerpt and `pdf` in the file; `report.pdf` is one span; `gz`; empty text shows no excerpt and no `No excerpt…`, button named `<sender>: <file>`; four matches show three names and ` and 1 more`; 360 px files line is one ellipsized line; `This channel` keeps only that channel's rows and the files line |
| A-1 mock fixture | `mock-search-check.mjs` (`node --test`) | `searchMessage` mirrors AS-1/AS-3: one names field, line-feed split, code-point ranges |
| A-2 owner path | scratch room at the base, protected (to be written against the candidate's embedded 0049) | stop; apply the Method's hand step; install candidate; start (ledger accepted); search a pre-install file name, send a new file and search it; restart, search again; history and attachments unchanged |
