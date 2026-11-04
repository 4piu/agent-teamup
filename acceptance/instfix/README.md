# INSTFIX slice cases

Spec: dev-notes `88f5f91`, `implementation/2026-11-03-instfix-install-defects-contract-claude.md` and `implementation/system/install.md`.

Run `TestINSTFIX` in `acceptance/followup` with `-tags acceptance`, `FU_BINARY`, `FU_EXPECTED_SHA256`, `IF_ENTRY` (the exact built launcher), `IF_SOURCE` (the exact source checkout), and a short owned `FU_SCRATCH`. `GOCACHE` and `GOMODCACHE` must name the ordinary existing shared Go caches; HOME and every installation destination are disposable. No native app or model turn is used.

| Case | Behavior oracle |
|---|---|
| A-1 | An actual Go-built launcher that exits1 is refused by self-update, with exact text and unchanged old launcher bytes. |
| A-2 | A second actual source install starts one second after the first reaches copying; it cannot remove the first run's folder while that first copy is active. |
| A-3 | SIGTERM sent to the exact owned installer PID during copying leaves no run folder after exit. |
| A-4 | A source core install replaces a stale Teamup-owned OpenCode plugin with the installed core's exact rendering. |
| A-5 | Three normative plugin source records render complete dir/local/release origins in plugin-ID order. |
| A-6 | A real room receives an attachment; its file is removed while stopped; backup prints the exact missing-attachment sentence and exits1. |
| A-7 | Destroy removes attachments and a host SQLite store created with the normative host schema, with no unrecognised-data report. |
| A-8 | Direct core invocation without TEAMUP_MANAGER_EXECUTABLE reports the existing absolute launcher selected from a private PATH directory. |

A-2/A-3 inject a slow source read with a fixture-only FIFO. A private keeper holds EOF until the observation/signal is complete; no copy loop, installer state, process outcome or lock is mocked. The tiny checkout's core deliberately exits1 after building: these cases concern staging lifetime before commit, so no successful activation is claimed. All child PIDs are owned and bounded; each is reaped, and the keeper is closed, even on failure. Real-source A-4 performs a full core build/install separately.

Keep the first raw JSON output, command/head/build hashes, one-second resources, per-installer logs and cleanup record. Each expected base failure must reach its named behavior oracle; setup failures are reported separately and never count as defect proofs. No live project, live HOME installation, shared port4179 or running worker is selected.
