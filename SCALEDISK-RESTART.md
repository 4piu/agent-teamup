SCALEDISK checkpoint (not a review candidate)

Assignment: msg_kmgp9r2js8szzme1sh2smajc94; due 06:30Z.
Base: redesign 9fba70b05e6245f1219fb14cab0541d7649260ea. Worktree scaledisk.
Frozen contract: dev-notes implementation/2026-11-04-scaledisk-files-bounds-contract-claude.md and interfaces/scaledisk.yaml.
Tests-first: 4c79d26e, behavioral failures retained in logs/SCALEDISK/carol/fail-first.txt.
Partial implementation: four settings/defaults/ranges/meaning strings and bootstrap snapshot; new logrotate writer implementing inode/flock/line protocol; plugin wrapper and starter header partly wired. Focused settings/snapshot/oversized-plugin-log cases pass (checkpoint-units2.txt). Initial compile failures retained separately in checkpoint-units.txt.

Remaining: finish runtime writer/fd2+live settings; shared connector writer and dismissal cleanup; replace outdated prior-log/plugin-byte-bound unit expectations with new rules; add meaningful shared writer concurrency/rotation/failure developer units; backup retention/linking/output and schema; attachment measurement/route/CLI; install/start cleanup and destroy ownership; OpenAPI/pinned snapshot field sweep; scoped build/vet/affected units; clean current-base reconciliation and handoff. UI is Uma's, acceptance/ untouched.

Interface blocker sent to Alice: request shape cannot distinguish default backup from --to pointing to that same default folder. Existing API requires nonempty target and CLI always resolves it. R-11 and R-12 require different retention effects for identical requests. Recommend empty/omitted target designate default (server resolves stamp), nonempty target explicitly --to. Await edited interface/ruling before implementing this seam. No runtime or live action authorized/needed.

Cleanup: unit-created fixtures removed; no live/model/native changes. Worktree and evidence retained for continuation.
