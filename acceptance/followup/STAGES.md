# Two-stage marking of the follow-up FUC cases (Claude-Tester, 2026-10-28, AGENTS two-stage testing)

Rule: **slice** = the observable is at the room API, CLI, a rebuilt connector or a rebuilt host, on a real server, and no component on the route is still unbuilt. **integration** = the route crosses a component that is not rebuilt yet (the old page, an old connector, the old host or session manager) or needs the complete redesign candidate. Integration cases are deferred, unchanged: never dropped or weakened.

| Case | Slice | Stage | Reason |
|---|---|---|---|
| FUC-1a..1j | S3 (1e start arm, 1j: S4) | slice | per-member overrides read through the room API and CLI |
| FUC-2a, 2b, 2c (send, question submit, reactions, status, acknowledge), 2c bridge, 2d, 2e | S1 | slice | room API and CLI against a real server; bridge through a tester-owned service |
| FUC-2f command-line arm, connector arm | S1 | slice | the CLI and the connector are rebuilt in S1 (their retry reader is removed there) |
| FUC-2f page arm | S1 | integration | needs the Web UI plugin and a browser; owned by W-6 |
| FUC-3a, 3b, 3d | S2 | slice | the three bootstrap routes on a real server |
| FUC-3c, 3e..3h (client wording in each client) | S2 | integration for the page and any client not rebuilt in S2; slice for the CLI | per client |
| FUC-3g launcher arm | S2 | slice | TestFUC3gLauncherRefusesOlderRoomWithoutRetry: native Web UI launcher to real room, no frontend/browser page; launcher minimum-2 build, exact 409/text, closed-handle 401 and no second bootstrap during 60 s of requests (A17/A18, delivery assignment 2026-10-28) |
| FUC-4a, 4b, 4i, 4c..4h, 4j, 4k | S5 | slice for the room's tab handling; integration for anything the launcher or page does | |
| FUC-5a..5h | S4 | slice (room/CLI); page wording is integration | |
| FUC-6a..6g | S4 | slice (config_schemas through the room); the Settings page is integration | |
| FUC-7a, 7c, 7d, 7e, 7b (standalone arm) | S1 | slice | the session manager and its attach command are rebuilt in S1 |
| FUC-7b plugin-section arm | S1 | slice | the section is read by the rebuilt manager. Observed FAIL on fe40ba8c: reload applied the key (see acceptance record) |
| FUC-8a, 8c | S1 | slice | documentation read |
| FUC-8b | P4f, P5 | integration | schema scan of the real database at those handoffs |
| FUC-9a..9g | P8 | integration | installed smoke, separately authorized |
| FUC-10a..10h | S5 | slice | VACUUM INTO copy through the room |
| FUC-11a, 11bc, 11 default burst, 11e | S1 | slice | plugin changes route on a real server |

## S3 cases (FUC-1), added 2026-10-28
| FUC-1a, 1b, 1c, 1d, 1e (refusal and start), 1f, 1g, 1h, 1i, 1k, 1l, 1m | S3 | slice | room files, CLI, bootstrap answers and event streams on a real server; no connector or page code runs |

## S3/S4 split (A22, S3 map rev 11, 2026-10-28)
| FUC-1e start arm (TestFUC1eDefectiveOverrideAtStartIsLeftOut), FUC-1m member-file half (TestFUC1mMemberFileProblemsNeverRefuseStart) | S4 | slice | warn-and-start is A9, S4; the S3 interim stops the room on a broken member file at start. Moved unchanged to acceptance/followup/s4_startup_test.go; skipped unless FU_STAGE=S4 |
| FUC-1m settings.json half (TestFUC1mStartOrder) | S3 | slice | refused-start guard |
| FUC-1m never-started arm (TestFUC1mNeverStartedProjectCreatesNoDatabase) | S3 | slice | refused start on a never-started project leaves no room.sqlite3 (reviewer R1 / MS8); passes on fcc85a75 as a guard |

## S4 cases (2026-10-28)
| FUC-5a, 5c, 5d, 5e; FUC-6a, 6b (room part), 6c, 6d, 6f; FUC-7b plugin-section arm; FUC-1e start; FUC-1m member-file half | S4 | slice | room files, CLI, `GET /v1/config`, a real session-manager bundle and a tester-owned fixture bundle with config_schemas. The S4-moved arms run with FU_STAGE=S4 |
| FUC-5b (A29: off, on, last_state after a room restart), 5f (server_stop on every stop), 5g (killed room), 5h (plugin supervision) | S4 | integration | need a real managed worker on the old host stack (A29 calls it interim) and the service-session close code; deferred to the complete redesign candidate, unchanged |
| FUC-6b Create part, 6e (host changes), 6g (uninstall) | S4 | integration | need a real host Create and a second host bundle; deferred unchanged |

## S5 cases (2026-10-28)
| FUC-4a, 4b, 4i (existing; 4i now reads A31 Q2), 4c, 4d (A7 retention), 4e, 4j, 4l (A31 Q2 pair rule); FUC-10 (50-tab churn, crash residue swept) | S5 | slice | room routes, the room's database (read-only SQL) and an operator stand-in; no launcher or page |
| FUC-4f (member removed), 4g (room restart with two stand-ins), 4h (agents unchanged: P3 C1 covers), 4k; A31 Q1 revoke, Q3 Duplicate Tab / `load` nonce, A30 sessionStorage and the Reload banner; FU4-B; I1 (`connection-retry.spec.ts:197-222` "reload creates a new tab" must now read "reload keeps the tab ID", A30) | S5 | integration | need the launcher, a browser page or client logic; owned by the Web UI lane (Codex-Tester-2) |
