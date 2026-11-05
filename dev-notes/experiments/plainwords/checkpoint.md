# PLAINWORDS drain checkpoint

## Changelog

- 2026-11-05: recorded assignment and install drain before implementation.

AT-145 is assigned to this lane by Dave in msg_kss5wvb8esp3xkhm3awajm7tjw.
Branch/worktree: plainwords, under teamup-work/worktrees/plainwords.
Exact assigned base: 0060e796699f66e68a0aba6f68e58085dc8b0534.
No product code or unit tests have been changed. No builds, tests, native
sessions, or room workloads have started in this session.

Dave's later drain message msg_czky0b3k67bhfv08j0t2e3qn58 takes precedence:
stop at this checkpoint and wait for Dave's explicit post-install resume.
No Teamup checkpoint reply is requested. The original completion deadline
is 2026-11-05T19:30:00Z; delivery scheduling belongs to Dave after the drain.

## Resume

Read the frozen task contract from the repository's shared dev-notes:
implementation/2026-11-05-plainwords-page-refusals-in-plain-words-contract-claude.md.
It explicitly says launcher-local interfaces are in the contract and system
spec, with no separate interface file. Read the named page.md sections.
Implement P-1 through P-7, with developer-owned unit failures first (A-9).
Tess owns A-1 through A-8 and acceptance; Rex owns independent review.
The host command-result half belongs to a later Go card.

Keep ONESTREAM separate: its worktree is clean at
efde4f55397d601bb4bc46a9f765aea171f9f4eb. Resume that card only from its
branch/spec when Tess's cases and Rex's findings arrive. PLAINWORDS overlaps
ONESTREAM in browser-session.ts and server.go. Record exact shared lines in
the completion packet. Whichever lands second rebases and regenerates assets.

Before review, reconcile to current main under the assigned overlap rules;
main was already 5abbb3f3 at intake, later than the assigned base.
Batch any undefined interface, behaviour or text questions directly to Alice.

Required handoff gates: build, vet, gofmt, scoped Go tests (plugins/webui
with -race), frontend npm ci/test/build and type checks, committed shipping
assets, empty asset diff after fresh build. Follow the contract's gate scope
and the repository once-per-proof testing rules. No gate has run yet.
Resource constraint: load under about 12, with 2 workers.

Cleanup: no processes, servers, containers, temporary homes, or test outputs
created. Retain the assigned plainwords worktree and this checkpoint for
resume. ONESTREAM and main remain unchanged.
