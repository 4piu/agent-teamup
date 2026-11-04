SCALEDISK checkpoint — NOT review-ready

Assignment: msg_kmgp9r2js8szzme1sh2smajc94; completion due 06:30Z.
Worktree/branch: teamup-work/worktrees/scaledisk / scaledisk.
Base 9fba70b05e6245f1219fb14cab0541d7649260ea; current redesign has advanced, reconcile before handoff.
Spec: dev-notes implementation/2026-11-04-scaledisk-files-bounds-contract-claude.md + interfaces/scaledisk.yaml; latest ruling 801e97f / msg_sr29zsp5jvggm0ydre9jbz9s6w implemented (empty target default; explicit target never prunes during that call).

Implemented: four settings/defaults/ranges/meanings and bootstrap snapshot; shared flock/inode/line writer, runtime fd2 and live policy, plugin pipe and connector sinks; dismissal fences/removal/start retry; default retention/staging cleanup/attachment hard-links/fallback counts/API+CLI output; storage measurement/operator route/offline CLI; install/start superseded plugin cleanup; destroy inventory; API schema/route inventory. UI and acceptance/ untouched.

Evidence: teamup-work/logs/SCALEDISK/carol/.
- fail-first.txt: original base behavioral failures (tests-first 4c79d26e).
- checkpoint-gates.txt: full affected suites passed except localroom's old unattached-PID expectation (now corrected to shared file).
- checkpoint-delta.txt: latest plugin/shared writer/connector diagnostic focused suites PASS after fail-soft host + locked fd2 refinements.
- checkpoint-vet.txt: affected go vet PASS; go build ./cmd/teamup ./cmd/teamup-core PASS.
- contract-conflicts.txt: TWO INTENTIONAL FAIL-FIRST CASES, awaiting Alice's rule/interface resolution. No broad-green claim.

Decision blockers:
1. R-10 classifies a stamp-named explicit --to backup in the default folder as owned; later R-11 default retention deletes it, contradicting R-12's never-removed promise. TestExplicitStampBackupSurvivesLaterDefaultRetention reproduces. Need persistent protection representation / classification ruling. Recommend a manifest flag for explicit targets excluded from pruning; keep eligible as previous backup per R-15 if intended.
2. Normative slice ErrorBody forbids details, but existing writeError always emits details:{}; existing protocol ErrorBody also has a code enum excluding storage_unavailable. TestStorageErrorMatchesSliceInterface demonstrates the wire mismatch. Need ruling: retain current shared envelope by amending YAML (recommended), or route-local two-field errors / broad shared error change. Do not silently modify all API error surfaces. Current product uses the existing envelope pending ruling.

Next: implement both rulings and turn the two regressions green; check backup removal-failure retry, fd2 subprocess, live policy and build cleanup wiring sufficiently; run final affected suites incl chat and localroom, race focused writer if appropriate; reconcile current redesign and scope overlaps; build/vet; clean exact-head review handoff with units/evidence and limitations. Remove this temporary restart note at final handoff.

Cleanup: model-free unit fixtures/processes removed by tests; no real native app/model calls, live room, owner-store copies or install changes. Owned worktree and evidence retained. No work assigned to subagents.
