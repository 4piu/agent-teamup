# AT-185 first acceptance tranche

Tester-owned, model-free black-box tests: real scratch server/store, real Claude
BYOC MCP connector, controlled authenticated native host socket. No live room,
credentials, real native app or model is used. Expectations come from the owner
use case, independent case list and resolved observable oracles. Public protocol
schemas and existing acceptance helpers supply setup syntax only.

Do not run without the current heavy-slot grant. Run from this worktree. Build
the exact baseline or reviewed candidate separately and pass its absolute path
in `AT185_BINARY`. The original complete-idle fail-before case writes no new
setting, so baseline setup can reach the feature assertion. Additional setting
cases use the owner-approved configuration. Tester sources stay identical for
the baseline and candidate builds.

```sh
go build -o /home/foo/teamup-logs/at185/teamup-baseline ./cmd/teamup-core
go test -tags acceptance -c -o /home/foo/teamup-logs/at185/at185.test ./acceptance/at185
AT185_BINARY=/home/foo/teamup-logs/at185/teamup-baseline /home/foo/teamup-logs/at185/at185.test -test.v -test.run '^TestIdleCompleteContentActAndAckWithoutInbox$' -test.timeout 3m
AT185_BINARY=/absolute/path/to/exact-reviewed-candidate /home/foo/teamup-logs/at185/at185.test -test.v -test.timeout 12m
```

The baseline build must come from the named base `2605b4a4d8cedba3d22de2b5faa672e28fed0534`
(this tester-only branch has unchanged product code). Every saved gate log must
begin with the actual command, product build commit and tester commit; save
complete stdout/stderr. The pre-change first assertion should fail because the
successfully delivered short wake lacks the message IDs/full bodies, not
because bootstrap rejects a new config setting. The old-base reproduction is
retained as historical evidence; current-base fail-before is not yet executed.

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

Remaining final acceptance: execute the authored route matrix and setting cases;
shared managed hold and established tmux route if changed;
notices, attachment-only messages, unavailable files; empty/failed content read
via fault injection; concurrent arrival/ack/instruction changes; native session
switch/reconnect/offline recovery; managed Pause lifecycle; exploratory and any
applicable desktop/phone checks. Configuration invalidity is developer-unit
coverage. No billing or quota reduction is inferred from controlled-host calls.

Scratch rooms and connector stderr stay under `/home/foo/teamup-logs/at185/`.
Successful scratch fixtures remove only their own room after shutdown; failed
fixtures retain evidence for inspection. The harness never installs to live
state. No acceptance tests have been run at initial handoff; light compile only.

## Independent extension while implementation proceeds

The original baseline reproduction subsequently reached the expected missing
content assertion after a documented executable-selection fixture correction.
Its logs remain under the card's evidence directory; do not rerun it for this
extension. The following extension cases are authored and compiled, not run.

Additional controlled builds, from the same exact product candidate as the
core executable:

```sh
go build -o /home/foo/teamup-logs/at185/teamup-manager ./cmd/teamup
go -C plugins/session-manager build -o /home/foo/teamup-logs/at185/teamup-session-manager ./cmd/teamup-session-manager
go -C conformance/fixture-codex-app-server build -o /home/foo/teamup-logs/at185/fixture-codex-app-server .
go test -tags acceptance -c -o /home/foo/teamup-logs/at185/at185-extension.test ./acceptance/at185
```

After the explicit heavy-slot grant, pass these paths plus the exact reviewed
core build to the compiled tester binary:

```sh
AT185_BINARY=/absolute/path/to/reviewed/teamup-core \
AT185_MANAGER_BINARY=/home/foo/teamup-logs/at185/teamup-manager \
AT185_SESSION_MANAGER_BINARY=/home/foo/teamup-logs/at185/teamup-session-manager \
AT185_CODEX_FIXTURE_BINARY=/home/foo/teamup-logs/at185/fixture-codex-app-server \
/home/foo/teamup-logs/at185/at185-extension.test -test.v -test.timeout 8m \
-test.run '^(TestManagedCodexIdleStartAndBusySteerKeepTheirDistinctPayloads|TestInstalledOpenCodeAndCopilotQueueRoutesStayShortAtIdleAndBusy|TestCodexBYOCQueueOnlyStaysShortAndBusyNormalWaits|TestFailedContentReadFallsBackWithoutConsumingMailOrStartingLoop|TestRetiredNativeSessionReceivesNoNewWakeAndMailRemainsDiscoverable)$'
```

Managed Codex uses the actual installed session-manager service, managed
connector/driver and existing conformance app-server host. The first eligible
idle start must carry full content; busy priority steering stays short, and
busy normal mail waits for idle. A warmup lets the existing host present pending
instructions through an ordinary inbox read. That host intentionally reads on
every wake, so its resulting seen state is not evidence of automatic feature
side effects. Native ledger method arguments, activity and unread state supply
the separate oracles. The fixture version/config selects only the model-free
conformance host; it is not a shipping harness-version restriction.

OpenCode and Copilot load the real installed generated wrappers, which spawn
the actual bridge and talk to the scratch server. Only the native API endpoint
is controlled. Assert short content and exact queue/steer/enqueue arguments at
both observed idle and busy, then acknowledge through the real wrapper tools.
These are wrapper/bridge/server integration cases, not standalone JS unit mocks
and not proof of a real OpenCode/Copilot application's native execution.
Codex BYOC separately exercises the real MCP connector and controlled native
queue executable, including busy-normal deferral and idle delivery.

A namespace relay forwards the real server protocol and rejects the first
recipient inbox response with 503. The failed content wake must remain a short
hint, leave mail unseen/unacknowledged and cause no extra read/wake within two
seconds; a later batch can read successfully. Owned namespace/relay processes
close before scratch-server cleanup. The retirement case detaches the current session,
checks no new native delivery and durable unread mail, then explicitly reads
and acknowledges through a fresh same-subject connector. It does not assert
unconditional replay on reconnect. The original tranche covers restart/Pause
and pending room/channel instructions.

Still excluded: real native apps and provider calls; shared managed hold;
tmux; all file/notice
variants; empty or incomplete HTTP response injection; concurrent late-policy,
arrival/ack and full native-session-switch race matrix; managed Pause lifecycle;
longer-run loop/coverage checks and exploratory/UI acceptance. No model billing
or quota savings are inferred. All runtime setup remains unverified until the
independent execution slot is explicitly granted.

## Fresh tester alignment on current main

The original three tester commits were rebased unchanged onto
`2605b4a4d8cedba3d22de2b5faa672e28fed0534`, with identical stable patch IDs
and no conflicts. New tester changes preserve every existing oracle, including
the 8192 default checks and exactly one background request after the injected
503. Pending-instruction fallback now also asserts that the instruction itself
is absent from the wake and still appears on the next ordinary tool.

Additional authored cases:

- Configured zero/off and one-byte budgets keep summary retrieval and durable
  unread mail; a configuration edit does not affect existing or reconnecting
  connectors before restart, in either enable/disable direction.
- Whole final native text is counted as UTF-8 bytes. A large-budget complete
  payload calibrates a fresh-room exact-fit case; equality must be demonstrated
  by its actual final byte length, then a one-byte-smaller setting falls back.
  If equivalent fixtures produce different lengths, stop on the fixture
  failure and preserve the output; do not assume the boundary or weaken it.
- An ordinary 20-entry complete workload is shown to fit the wake budget while
  exceeding a smaller tool-result budget. Reducing only the latter causes
  summary fallback. Entries are paced at 1.1 seconds to respect the established
  operator rate. Both complete-set and fallback/no-consumption oracles remain.
- A large wake budget leaves the ordinary 64-byte excerpt setting unchanged;
  the incomplete body requires retrieval and never appears as a full wake.
- A transparent fault proxy holds a fully received real inbox response while
  later mail arrives. The wake contains the one read's snapshot; later mail
  remains unseen/unacknowledged and participates in a later discovery batch.
  This is not a barrier after the final connector delivery-fence read.

No case asserts a `wake_budget` wire field. Settings are server-generation
behavior, not a mandate for transport syntax. Instructions are never injected;
pending applicable instructions require fallback, and the late check is best
effort, not an atomic policy fence. Already-handled items may repeat in stale
wakes; explicit acknowledgements are per-ID and idempotent.

Current prerequisites still needing separate evidence: supported read-only
durable ledger observations; deterministic public final-fence/session barriers;
shared managed hold surface; established compatibility/tmux surface if changed;
notice/file setup and mention-expansion excerpt fixture. No product seam or
schema is guessed to fill these gaps. The existing model-free managed Codex
case is retained, as are all four shipping BYOC integrations.

Use one compiled binary for the baseline and later exact-candidate batch. After
the separate current heavy-slot grant, first select only the original
`TestIdleCompleteContentActAndAckWithoutInbox` with a three-minute timeout.
After independent source approval, run the entire authored batch once with all
four build environment variables shown above and a fifteen-minute timeout.
Do not run both historical tranche invocations and repeat their cases. New
artifact paths and the actual tester/product heads must be recorded in every
log. No acceptance/server/native-host runtime was performed during alignment.

## Observation and fault follow-up

The scoped current-main fail-before subsequently ran using the pinned compiled
alignment binary at `a7dc4c0100ce63c070f9a61f4b22bc7044c551b5`. After positively
observed current idle, a real 109-byte summary wake lacked the first unread ID
and full body: the required feature failure. No rerun occurred; the heavy slot
was explicitly released. This does not execute the following newer cases.

The real-server fault topology is adapted from the existing tester-owned AT-188
namespace relay. It preserves ordinary runtime identity and peer UID checks,
captures an entire successful real response, then holds its original bytes
before the connector receives them. It supports both inbox and delivery-fence
responses. A pathname rename is not used for the server's abstract endpoint.
Linux, `bwrap`, `nsenter` and available user/network namespaces are runtime
prerequisites; availability of commands alone is not a topology pass.

New cases, authored but unexecuted:

- Hold the successful final fence response after the inbox read, retire its
  current session, release the original response and assert no stale native
  handover. Mail stays unread and explicitly usable. The separate late-Pause
  case is preserved unchanged at branch `test-at191-preserved` for AT-191;
  it is excluded from AT-185 under accepted amendment A9.
  Private traces distinguish response served/held/released/cancelled. A safe
  cancellation does not independently prove which final currency guard ran;
  exact-head source review and bounded mutants supply that distinction.
- Read the scratch durable store using SQLite read-only mode and one read
  transaction. Confirm actual table/column presence before recording mailbox,
  notices, correlations, health and replay rows. Compare recipient seen/ack/
  coverage between the held inbox response and held final-fence response;
  retain complete observations before/after native delivery and explicit ack.
  These are bounded observation intervals. Outer delivery lifecycle changes
  are not attributed to preparation; SQL does not observe memory-only policy
  presentation, coalescing, lease timers or connector instruction state.
- Run the actual session-manager managed Claude compatibility driver against
  the existing tester-owned model-free stream-JSON host protocol. Even with
  public idle activity, this compatibility route has no fresh idle-start
  receipt and stays summary-only, with unchanged recipient seen/ack state.
  The controlled native host performs no inbox read and makes no provider call.

The embedded Claude Python fixture is adapted from `acceptance/at187/native.py`;
its fixed version advertises that controlled fixture's protocol only. No other
tester path was edited. Its native message ledger is private scratch evidence.

Shared managed hold and established tmux still need supported fixture setup
facts (public launch/configuration and native action/activity interface).
Their absence remains an explicit acceptance blocker, not an assumed pass or
silently accepted exclusion. Notice/file variants, mention-expanded excerpts,
empty/incomplete-response faults and the broader concurrent ack/instruction
matrix also remain pending. A further runtime grant is required for every new
case; the earlier scoped baseline grant is exhausted and released.

## Remaining content and actual tmux cases

Additional tester-only sources, authored without runtime execution:

- Public multipart admission of attachment-only and text/file messages; a
  fitting wake preserves message/file identity and usable file bytes. Removing
  that scratch attachment through the public API produces an explicit 410 and
  visible removal metadata or summary retrieval, never a silently usable file.
- A short annotated source expands its member mention beyond the unchanged
  ordinary excerpt setting. Require summary and an incomplete ordinary inbox
  entry despite the larger wake allowance. Names are set before connector
  bootstrap to avoid conflating presentation-cache propagation with excerpts.
- Generate a real delivery-closed notice by dismissing the scratch recipient of
  an agent's sent task; check notice-only and mixed inbox presentation, explicit
  notice acknowledgement and its durable state. No notice is inserted by SQL.
- Inject an empty or explicitly incomplete real inbox response using only
  declared public fields. Require summary, exactly one preparation request,
  unchanged unread state and subsequent complete ordinary retrieval.
- Withhold the successful inbox response until the existing request bound
  expires; require summary, one request, unchanged mail and later retrieval.
- A second authenticated HTTP connection explicitly acknowledges while a read
  response is held. Later mail keeps its discovery opportunity; stale handling
  may repeat the old item but cannot undo acknowledgement or consume later mail.
- Drop the acknowledgement response only after the real upstream operation
  commits, then retry its named ID. The durable acknowledgement timestamp/session
  remain unchanged and unrelated later mail remains unread.
- Change room instructions while a read is held. No instruction may enter the
  wake, and it must remain available on the next ordinary tool. Because event
  arrival in connector memory has no public exact oracle, either complete old
  snapshot or summary is valid in that race; no atomic policy fence is assumed.
- Enable the public `--compatibility-submit on` installer option and launch the
  actual connector beneath an actual owned tmux pane. A controlled terminal
  observes real bracketed paste plus Enter and only then runs the installed
  UserPromptSubmit hook with that observed prompt. No receipt is fabricated or
  sent directly to the server. Preserve terminal/hook/ledger evidence. Actual
  tmux/namespace/hook setup is unexecuted and can still produce a fixture blocker.

Shared managed hold remains a genuine authenticated-setup gap. The authorized
public CLI and wire declarations identify Copilot's `copilot/execute-prompt`
start method, but the inspected manager bridge fixtures use a synthetic
`fixture-service-authority` in `ManagedContext`, with service enablement,
binding/acquisition and command/epoch ownership. They do not provide a working
real-server launch recipe. Do not mint those identities or claim that a plain
unmanaged stdio client exercises the managed route. A real manager/ACP controlled
host fixture or supported bootstrap/context procedure is needed before that
case can be committed as executable proof. No Pi/other harness is introduced.

Source facts in the coordinator's review-boundary packet establish that
wake-health notices go only to active humans, not to the affected agent. They
have no unsolicited agent-wake content route. Delivery-closed notices remain
the real agent notice case; no human notice is seeded onto an agent mailbox.

## Recovery after the first exact-candidate acceptance batch

The c71/9b5 batch's OpenCode queue-content violation is retained unchanged.
The following tester setup defects were corrected without changing outcomes:

- Raw mention/multipart senders attach the real scratch human to their operator
  session; control-only operator sessions remain unchanged.
- SQLite read-only URI connections explicitly set `uri=True`, retaining
  `mode=ro`, query-only mode and a read transaction.
- Incomplete/excerpt and continuation conditions inspect actual ordinary tool
  TEXT, including the requested message ID and positive continuation cursor;
  they no longer search that text for JSON field syntax. Removed-file text
  still requires an explicit removal indication.
- The old-session isolation case blocks replacement bootstrap through the fault
  proxy while retaining the same no-old-native-effect assertion. It observes
  an actual blocked reconnect, then permits a fresh connector for discovery.
- Both managed fixtures use a short owned temporary alias for private control
  paths, which otherwise exceeded their named 100-byte bound before native
  initialization. Actual control files remain under the card's scratch logs;
  the private `/tmp` alias is self-cleaning after children stop.
- Copilot waits through the installed root SessionStart hook for actual bridge
  readiness before attempting its bound-root pre-tool hook.
- The real tmux peer launches the installed MCP command with its installed env,
  preserving the installer-provided compatibility opt-in; raw terminal bytes
  are retained before framing is parsed. Paste/Enter and installed-hook
  receipt assertions remain unchanged.

Focused fixture-unit checks exercise text-condition negatives, replacement
bootstrap isolation, socket path size and owned temporary-alias cleanup. They
start no server/native host/model. Their success is not acceptance.

The genuine shared managed Copilot recipe in the coordinator's source-fact
packet requires a real selected Copilot binary, copied user auth, explicit
model/effort, ACP capabilities/catalog, genuine ownership context and onboarding
tool attachment. It is not provider-free. Under the current model-free scope,
shared managed hold remains one explicit executable-setup blocker; synthetic
service authority or invented ACP authentication is not substituted.
