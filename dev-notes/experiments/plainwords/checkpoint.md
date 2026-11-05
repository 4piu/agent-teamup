# PLAINWORDS developer checkpoint

## Changelog

- 2026-11-05: resumed after install drain, rebased to cbcc40f2, implemented P-1 through P-7 and developer unit cases.
- 2026-11-05: recorded assignment and install drain before implementation.

AT-145, assigned by Dave in msg_kss5wvb8esp3xkhm3awajm7tjw; resumed by
msg_mtmbe19sr5h2tx9pwqna4nphpw, then msg_4ab7hfzh4q6m9pba2qzpffr6bg.
Branch/worktree: plainwords under teamup-work/worktrees/plainwords.
Assigned base: 0060e796699f66e68a0aba6f68e58085dc8b0534.
Reconciled base: cbcc40f27ecb1ec1c54060f85c7b61c3c5d99eee.
Completion packet deadline: 2026-11-05T21:30:00Z.

## Implementation

P-1: the proxy retries a non-replaced room 401 once, preserving method, path,
query, headers and body. Ordinary bodies are retained under the existing
8 MiB JSON cap, before the first send: an auth refusal can precede body
consumption. Multipart remains streamed. A non-replayable body or second
401 receives the contract's 503 room_reconnecting. Core owns handle retirement
and synchronized reconnect already; no change to that lock path was needed.
An error while reading the bounded body stays an upstream read error on the
first attempt, preserving the existing JSON-cap behaviour.

P-2: denied overlay text comes from the contract's code table; raw refusal
goes to the console. Revocation retains its separate sentence.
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
No acceptance or native runs have been performed by this developer.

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
Final full-suite and build proof is in the handoff manifest in that log folder.

## ONESTREAM overlap and order

Dave directs PLAINWORDS to land first. ONESTREAM remains separate and clean
at efde4f55397d601bb4bc46a9f765aea171f9f4eb, resuming from its branch/spec
when Tess's cases and Rex's findings arrive.

PLAINWORDS changes browser-session.ts constructor line 51 and deny lines 145ff;
ONESTREAM's changed stream lifecycle lines intersect deny's shutdown line and
constructor's surrounding listener setup. In server.go, ONESTREAM changes
claimTabStream's signature/call immediately beside PLAINWORDS proxy setup;
PLAINWORDS changes proxy body/send handling plus host/asset refusal sentences.
The server asset refusal is next to ONESTREAM's removed browserPresence method.
Both touch main.tsx (PLAINWORDS entry failure text, ONESTREAM stream setup).
These are separate branches. ONESTREAM must rebase after PLAINWORDS lands and
regenerate shipping assets rather than hand-merging generated output.

Cleanup: no native sessions, room servers, containers, credentials, or live
state created/changed. Keep the assigned worktree, branch and node_modules
for review fixes until landing; retain logs until the install smoke, when
Dave owns their cleanup. Scratch temp files are removed after the gates.
