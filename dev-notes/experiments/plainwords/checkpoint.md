# PLAINWORDS developer checkpoint

## Changelog

- 2026-11-05: fixed the self-revoke receipt/denial race from Rex P2-1, adopting the ordering regression and failed/lost receipt controls.

- 2026-11-05: recorded gate results, corrected exact ONESTREAM overlap, and prevented transport-level replay after a lost write response.
- 2026-11-05: resumed after install drain, rebased to cbcc40f2, implemented P-1 through P-7 and developer unit cases.
- 2026-11-05: recorded assignment and install drain before implementation.

AT-145, assigned by Dave in msg_kss5wvb8esp3xkhm3awajm7tjw; resumed by
msg_mtmbe19sr5h2tx9pwqna4nphpw, then msg_4ab7hfzh4q6m9pba2qzpffr6bg.
Branch/worktree: plainwords under teamup-work/worktrees/plainwords.
Assigned base: 0060e796699f66e68a0aba6f68e58085dc8b0534.
Reconciled base: cbcc40f27ecb1ec1c54060f85c7b61c3c5d99eee.
Fix head deadline: 2026-11-05T22:30:00Z; Rex delta review 23:30Z; Tess affected acceptance 2026-11-06T00:30Z.
Current base is main f06a9c03a76f1472b2e22f5aa8f5c77da051a109 (three tester-only corrections after cbcc40f2).

## Implementation

P-1: the proxy retries a non-replaced room 401 once, preserving method, path,
query, headers and body. Ordinary bodies are retained under the existing
8 MiB JSON cap, before the first send: an auth refusal can precede body
consumption. Multipart remains streamed. A non-replayable body or second
401 receives the contract's 503 room_reconnecting. Core owns handle retirement
and synchronized reconnect already; no change to that lock path was needed.
An error while reading the bounded body stays an upstream read error on the
first attempt, preserving the existing JSON-cap behaviour. Buffered bodies
are wrapped as an ordinary reader so net/http cannot infer GetBody and
automatically retry a POST with an Idempotency-Key after response loss; only
the explicit 401 path replays.

P-2: denied overlay text comes from the contract's code table; raw refusal
goes to the console. Alice's bc8bcbd correction specifies external revocation
as unauthenticated; the separate no-body sentence is only self-revocation.
Rex's P2-1 found that the successful self-revoke receipt can arrive after the
stream failure/activation has denied access as unauthenticated. The stopped
guard now permits a no-body denial to update text only in the denied state.
It does not reopen the gate, rerun shutdown or revive disposed ready pages.
TrustedClientsStore still invokes it only after a confirmed successful receipt;
refused and lost receipts keep the authentication-denial sentence.

The adopted browser-self-revoke-order.test.ts uses the real BrowserAccess,
TrustedClientsStore and createBrowserTransport. Rex's original regression is
retained with two added failed/lost receipt controls. Fail-before: one failed,
two passed; after fix: the five order/outcome cases and two affected existing
unit files pass (60 cases). Evidence: logs/plainwords/self-revoke-fix/.
P-3: worker actions/Create/Add existing show raw room wording only for the
contract's reviewed code list. Everything else uses failureText.
P-4: card and History keep host result_text and omit generated undo-code lines.
P-5: launcher host/asset refusal pages use the two frozen sentences.
P-6: malformed stored tab IDs are regenerated and saved; refused storage keeps
its existing in-memory recovery and notice.
P-7: invalid entry paths, malformed entry metadata and foreign-project proof
have the frozen repair text; raw reasons go to console.

The contract is shared under the repository's dev-notes/implementation:
2026-11-05-plainwords-page-refusals-in-plain-words-contract-claude.md.
It explicitly defines launcher-local interfaces without a separate interface
file. The host command-result half is a different card and is not changed.
Tess owns A-1 through A-8 and acceptance; Rex owns independent review.
Developer scratch proof of the affected self-revoke path is required before
returning the fix; it uses Tess's existing real-room harness and committed
case unchanged. It is not independent tester acceptance. Current proof and
head state are recorded in logs/plainwords/self-revoke-fix/packet.md.

## Evidence

Gate commands and outputs, including first failures, are retained in
teamup-work/logs/plainwords/. Each gate log identifies its command and head.
The fail-first Go log is go-fail-first-corrected.log: read, write, twice-refused
and upload cases fail with 401. The original go-fail-first.log preserves a
fixture failure (nil body passed to io.ReadAll), corrected before that proof.
web-fail-first-corrected.log: 11 expected failures, 80 passes. The preceding
web-fail-first.log preserves an invalid filtered npm-test invocation rejected
by UNITLOUD; direct vitest is used for scoped development tests instead.
go-early-refusal-first.log preserves the additional case that caught failure
to replay a JSON body when an upstream refuses before reading it.
The first delta frontend run kept two obsolete text expectations; both were
updated to the contract's exact sentences, without loosening their assertions.
Final proof is in the handoff manifest in that log folder. npm test passed
127/127 files, 1279/1279 cases. Build/type check and fresh asset rebuild passed
with no asset diff. Go build/vet/gofmt passed. The first full Go race attempt
failed during fixture setup because the chosen TMPDIR exceeded Unix socket
path limits; go-race.log retains it. A second run with /var/tmp/pw-145 found
one product regression: TestProxyMarksPostCommitResponseLossAndDefinitePreSendFailure
observed an automatically retried response (201 instead of 502), caused by
http.NewRequest inferring GetBody from bytes.Reader. The wrapper above fixes
that cause; the targeted regression passes in go-no-transport-replay-delta.log.
Final Go delta gates cover the affected proxy/body paths; unchanged passing
Go tests and frontend/asset results carry forward unchanged.

## ONESTREAM overlap and order

Dave directs PLAINWORDS to land first. ONESTREAM remains separate and clean
at efde4f55397d601bb4bc46a9f765aea171f9f4eb, resuming from its branch/spec
when Tess's cases and Rex's findings arrive.

At the frozen ONESTREAM tip, browser-session.ts is identical to its merge
base: the anticipated overlap named in dispatch has no shared changed line
there. PLAINWORDS changes its constructor and deny text independently.
In server.go ONESTREAM changes the claimTabStream call near line 727;
PLAINWORDS changes the neighboring proxy body/send logic near lines 739-816.
PLAINWORDS changes the asset-error line near 445, next to ONESTREAM's removed
browserPresence method. main.tsx has a direct same-line overlap: ONESTREAM
moves the fatal handler to showFatal while PLAINWORDS changes its fallback
sentence on that line. PLAINWORDS also adds a console warning in the entry
catch; ONESTREAM adds tab-slot admission before that entry path.
These are separate branches. ONESTREAM must rebase after PLAINWORDS lands,
keep the new fatal fallback sentence and regenerate shipping assets rather
than hand-merging generated output.

Cleanup: no native sessions, room servers, containers, credentials, or live
state created/changed. Keep the assigned worktree, branch and node_modules
for review fixes until landing; retain logs until the install smoke, when
Dave owns their cleanup. Scratch temp files are removed after the gates.
