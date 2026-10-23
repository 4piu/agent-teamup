# AT-185 first acceptance tranche

Tester-owned, model-free black-box tests: real scratch server/store, real Claude
BYOC MCP connector, controlled authenticated native host socket. No live room,
credentials, real native app or model is used. Expectations come from the owner
use case, independent case list and resolved observable oracles. Public protocol
schemas and existing acceptance helpers supply setup syntax only.

Do not run without the current heavy-slot grant. Run from this worktree. Build
the exact baseline or reviewed candidate separately and pass its absolute path
in `AT185_BINARY`; no new setting is written, so baseline setup can reach the
feature assertion. Tester sources remain on this branch for both builds.

```sh
go build -o /home/foo/teamup-logs/at185/teamup-baseline ./cmd/teamup-core
go test -tags acceptance -c -o /home/foo/teamup-logs/at185/at185.test ./acceptance/at185
AT185_BINARY=/home/foo/teamup-logs/at185/teamup-baseline /home/foo/teamup-logs/at185/at185.test -test.v -test.run '^TestIdleCompleteContentActAndAckWithoutInbox$' -test.timeout 3m
AT185_BINARY=/absolute/path/to/exact-reviewed-candidate /home/foo/teamup-logs/at185/at185.test -test.v -test.timeout 12m
```

The baseline build must come from the named base `86578f1b35ae959ca2a30f1b781289d503a1ced3`
(this tester-only branch has unchanged product code). Every saved gate log must
begin with the actual command, product build commit and tester commit; save
complete stdout/stderr. The pre-change first assertion should fail because the
successfully delivered short wake lacks the message IDs/full bodies, not
because bootstrap rejects a new config setting. This is anticipated until run.

Covered: complete idle content and real reply/explicit ack without inbox; partial
handling and repeated ack; no automatic seen/ack, no extra wake in a bounded
two-second observation, later-mail discovery; oversized multibyte body, combined
backlog and a real 101-entry continuation; ordinary prompt and busy socket
summary; pending room/channel instructions still presented on the next tool;
durable Pause fence across server restart, connector recovery, subsequent fresh
mail, and foreign-session refusal. The continuation fixture takes about two
minutes because it respects the operator send rate. Tests are serial.

Scope limits: no claim of atomic late-policy checks or unconditional native
at-least-once delivery. A post-restart fresh send provides a new delivery
opportunity; durable mailbox and Pause are independently observed. Wake/read
coverage internals are not inspected: visible mail state, later mail and absence
of an extra loop are the external checks. Exact coverage/presentation and
outstanding behavior still need final acceptance evidence beyond that window.

Remaining final acceptance: Codex/OpenCode/Copilot/managed route matrix and
queue-only paths; tmux route; exact 8192/equality/one-byte-over formatting;
notices, attachment-only messages, unavailable files; empty/failed content read
via fault injection; concurrent arrival/ack/instruction changes; native session
switch/reconnect/offline recovery; managed Pause lifecycle; exploratory and any
applicable desktop/phone checks. Configuration invalidity is developer-unit
coverage. No billing or quota reduction is inferred from controlled-host calls.

Scratch rooms and connector stderr stay under `/home/foo/teamup-logs/at185/`.
Successful scratch fixtures remove only their own room after shutdown; failed
fixtures retain evidence for inspection. The harness never installs to live
state. No acceptance tests have been run at initial handoff; light compile only.
