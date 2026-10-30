# W-3b browser cases

Changelog: 2026-10-30 — initial tester-owned cases at product base bf73e6be, from P7 W-3b freeze 3738429 and Ready-requires correction 99a348b. No implementation changes. The final fixture completion also reports OpenCode's capability flags from frozen `p6-3.yaml` (all true, no auto-compact range), so the unchanged Change-model callers retain their precondition after W-3b starts reading flags. This remains a synthetic browser offer.

2026-10-30 — W3b-9 fixture correction: an unavailable adapter reports empty models/candidates and null defaults, retaining static capabilities/range; recovery restores the complete available offer (P6-2a). Initial rejected-report evidence is retained separately.

The normative oracles are P7 R-42–R-47, D-R21, R-24 and `implementation/interfaces/p7-w3b.yaml`. `w3b.real.spec.ts` expands W3b-1–W3b-9 to 25 cases per viewport (1280×800 and 390×844):

| Case | Executions per viewport | Coverage |
|---|---:|---|
| W3b-1 | 1 | Codex idle: exact action order and absence of Start/Stop task |
| W3b-2 | 1 | Claude idle: exact action order, no Compact |
| W3b-3 | 1 | Busy Codex and Claude; Stop task title/body, Cancel without a POST or ledger change, exact submit |
| W3b-4 | 1 | Compact title/body, Cancel without a POST or ledger change, exact submit |
| W3b-5 | 4 | Create/Add × default/200000; preselection, field order, integer payload |
| W3b-6 | 4 | Create/Add × all four invalid inputs/no range; disabled submit, exact refusal, no POST; absent field sends auto |
| W3b-7 | 3 | 200000/auto/null facts and placement after Model |
| W3b-8 | 6 | Null/auto/300000 prefill × done/refused; stopped worker, exact payload, close/refusal |
| W3b-9 | 4 | Create/Add × only unavailable Codex/mixed Claude; sentence/picker and host.updated recovery in the same form |

Method: actual core and Web UI routes with the committed base assets and the existing model-free followup protocol host. The fixture reports the frozen Claude/Codex capability shapes and returns explicit command results; it does not run a signed-in native app. The original W3-1–W3-17 specification file stays byte-identical. Its shared host fixture gains the P6-2a wire fields and a Codex offer.

Re-enabled P6 cases retain their command/result/context assertions. Compact uses an idle Codex report and the frozen W-3 title; Stop task uses a busy Codex report and adds R-43's body. The room Pause/Stop task walk now executes both configured viewports. Four mock cases in three source files expand to eight keys; the real keep/archive/delete Compact walks expand to six keys. The shared mock's own range/storage check adds two fixture-only keys and is not product acceptance.

The separate precondition repair (48fb2c43; composed as bd39d72b) seeds only the 29 affected demo keys, preserving all earlier assertions. Its permitted once-each rerun is recorded separately. Fail-first evidence and exact command/head records live at `teamup-work/logs/W3b/fail-first-bf73e6be/`; this case list is not an acceptance verdict.
