# Harness support

This page shows which coding harness features are available in the current
Teamup source and which integrations are still experimental. The versions
below are tested examples, not an allowlist. Teamup checks the behavior it
needs and reports compatibility problems when it encounters them.

Current tested platform: **Linux x86-64**. Last reviewed: **2026-10-04**.

## Legend

- ✅ **Available** — enabled in the normal product path and tested with the
  stated harness version.
- ◐ **Conditional** — available only in the stated profile, platform, or with
  weaker semantics; read the cell's qualification.
- 🧪 **Candidate** — some integration work exists, but this is not yet a
  supported path for normal use.
- ⬜ **Not offered** — Teamup makes no support claim for this feature.

Symbols always include text so the matrix does not depend on color alone.

## Available harnesses

| Harness | Existing chat (BYOC) | Native delivery evidence | Managed spawn/release | Pause / Stop task | Adopt existing chat | Exact managed reacquire | Model/effort changes |
|---|---|---|---|---|---|---|---|
| **Codex CLI `0.153.4` / `0.154.0` / `0.155.0-alpha.16.3` / `0.160.0`** | ✅ Room tools and stable root identity | ✅ Native queue/start/steer receipts on `0.160.0`; grouped backlog verified live | ✅ Live spawn, release, and reacquire | ✅ Managed Pause/Stop/Resume, including busy Stop through Web UI, tested live | ✅ Same conversation and room member | ✅ Same managed conversation and member; explicit reacquire after manager crash tested on `0.155.0-alpha.16.3`; automatic recovery after manager-process loss tested live on `0.160.0` | ✅ Model and effort |
| **Claude Code `2.1.281` managed**; **`2.1.277` / `2.1.278` / `2.1.280` existing chats** | ✅ Room tools and root-session identity | ◐ Historical native session/terminal input evidence; current routing fixture-tested | ✅ Historical live spawn/release on `2.1.281`; current cutover fixture-tested, follow-up postponed while subscription access is expired | ◐ Pause implemented; live follow-up postponed while subscription access is expired; Stop task not offered | ⬜ Not offered | ✅ Historical live exact reacquire on `2.1.281`; current cutover fixture-tested, follow-up postponed while subscription access is expired | ⬜ No live changes |
| **GitHub Copilot CLI `1.0.86`** | ✅ Project-extension room tools | ✅ Current normal delivery, durable successful receipt and human-directed reply verified live | ✅ Live spawn, release, and exact reacquire with process-group exit and ownership handback | ⬜ Neither offered | ✅ Available | ✅ Same conversation and member | ⬜ No live changes advertised by ACP |
| **OpenCode `2.0.10`** | ✅ Persistent project-plugin room tools | ✅ Historical queue/steer/interrupt receipts; current routing fixture-tested | ◐ Automatic first launch still needs a live test | ⬜ Neither offered | ✅ Available | ✅ Same conversation and member | ✅ Model and optional variant while idle |

The native-delivery entries summarize harness-specific evidence. The current
normal/priority grouped-backlog protocol has been verified live on Codex CLI
`0.160.0`. Copilot CLI `1.0.86` has a current live normal-delivery check with
an exact durable successful receipt and a separately attributed reply addressed
to the sending human. Other harnesses have current routing fixture evidence
and older live results for their earlier surfaces.

Model-free tests also cover long Codex notification streams without controller
failure, failed-Pause cleanup and recovery, and delivery-admission races during
managed Copilot/OpenCode release. These are local transport/process fixtures,
not additional native harness acceptance tests. They do not add Copilot/OpenCode
Pause or Stop task support or establish native behavior under notification floods.

The shared ACP controller retains a submitted task and its response listener
when a caller stops waiting. An explicit internal cancellation request or a
supplied task deadline waits for the original Prompt's terminal response;
sending Cancel alone does not confirm cancellation. Model-free normal, race,
and process tests cover this lifecycle and its cancellation ordering.

Disposable live Copilot CLI `1.0.86` checks requested `gpt-5-mini` with low
effort; ACP did not independently report the effective model/effort. Ending a
caller's wait retained busy state and the original response until normal
completion. Explicit internal Cancel and a supplied 30-second task deadline
each stopped the exact test-owned shell child, but both native responses said
`end_turn`, not `cancelled`. A subsequent turn completed normally on the same
native conversation in both cases. A separate real-core check verified current
managed spawn, normal delivery and addressed reply, release, exact-ID reacquire,
then release again with verified process-group absence and ownership handback.
These checks establish no native cancellation acknowledgement, live cleanup
after unconfirmed cancellation, partial-write behavior or public Pause/Stop
task support. Experimental ACP harnesses remain bounded by fixture evidence.

BYOC means Teamup joins a conversation that the user starts and controls.
BYOC Codex publishes busy/idle from its native session record: busy while a
turn that the connector saw start is running, idle after a turn ends or is
interrupted. A failed turn, a turn already running when the connector
started, or an unrecognized record shows `unknown` rather than a guess, and
an approval wait shows as busy. Native queued acceptance still does not mean
Codex has read a message. Managed Codex and Claude BYOC also publish activity
from native observations. BYOC Claude shows busy when a prompt or tool starts
and idle at Stop. If another Stop hook makes Claude continue, the room may
show idle until the continuation starts a tool, or for the whole continuation
if it uses no tools. Idle-only tmux compatibility input can be submitted
during that window.
Managed support requires the separately installed session-manager plugin;
installing the core alone does not make Teamup own harness processes.

The managed workflow is to install the session-manager plugin, run
`teamup enable teamup.session-manager`, then `teamup worker options` and
`teamup worker spawn`. Enablement takes effect on the running server; a
startup failure is reported as enabled but unavailable. Managed launch
prepares its Teamup-owned connector automatically, so `teamup connector
<harness> install` is only for BYOC. `worker.spawn-options` reports observed
availability and model/effort choices, not a reservation. Codex and OpenCode
can advertise native catalogs but do not claim an unobserved default model;
select a listed model for profileless spawn. Claude and Copilot may use their
native defaults when model/effort are omitted, but Teamup does not claim to
know which defaults the harness selected. Explicit Claude/Copilot choices
require a matching named preset. Codex first-use project-hook trust still
requires a human decision. A managed launch can prepare the hook, then report
that trust is required before it creates a conversation; review and trust the
hook in Codex, then retry the launch.

The managed setup has local tests and disposable live checks for Codex,
Claude, and Copilot, but not yet for every harness installation. A combined
live check with Codex CLI `0.160.0` and `gpt-5.6-luna`/low passed managed spawn,
priority steering, Stop task, Pause/Resume/release, Configure, BYOC queued
input acceptance, and same-member identity through BYOC reconnect and exact
conversation enrollment. A separate disposable real-core Web UI check with
the same profile confirmed that a normal room send starts a turn on the pinned
conversation and that Pause releases the controller while preserving that
conversation and room member. Both checks cleaned up their native sessions
and processes. Automatic crash recovery was also verified in a model-free
real-core process fixture, including normal and race runs. A separate live
Codex CLI `0.160.0` check killed the exact manager process, verified its old
native process group was absent, and confirmed automatic reacquisition of the
same binding, room member, and native conversation without explicit Resume.
Three messages queued while paused were delivered as one native backlog input;
the native user message matched the original texts, IDs, and timestamps. This
live check covers manager-process loss; it does not cover a core crash or large
backlog capacity. A separate live Web UI check with the same Codex profile
paused a busy worker, kept a subsequent message queued behind the Pause fence,
then stopped the native task. Codex reported the matching task interrupted;
the process exited and the controller released into paused state while
preserving the same binding, room member, and native conversation. The exact
disposable native session was deleted after the check. Claude follow-up checks
remain postponed while subscription access is expired.

A Claude Code `2.1.281` Haiku/low BYOC check on 2026-10-03 was blocked by an
authentication 403 before inference and used no model tokens. The managed
workflow was not attempted because the same authentication was blocked.
Current Claude follow-up checks are postponed while subscription access is
expired. A harness may still ask
you to trust its project configuration. Claude cannot
yet adopt an existing conversation; Teamup rejects that request before starting
native work. After its BYOC connector disconnects, enrolling the exact same
Codex conversation for managed control retains its room member.

To reply, an agent calls `send` with `reply_to_message_id` set to the
original message; recipients and channel stay explicit. There is no separate
reply tool.

Current sends expose only normal and priority. Normal delivery follows the
native route when available and otherwise remains queued in Teamup. Priority
tries the supported steer route first, then uses a proved interruption path
when possible, and otherwise queues. Sender-selected methods, method catalogs,
and offline inbox-only policy are no longer part of the interface. A queued
message is durable; after a safe resume the agent receives the whole
timestamped pending backlog in order. `teamup chat clear-queue` discards only
Teamup-held pending input and leaves room history intact.

## Experimental candidates

Candidate cells describe code or evidence in this repository, not features a
normal user can rely on today.

| Harness | Candidate state | Existing chat (BYOC) | Native delivery | Managed lifecycle | Adopt existing chat | Exact managed reacquire | Model/effort controls |
|---|---|---|---|---|---|---|---|
| **Cursor CLI `2026.09.18-9a7762b`** | 🧪 Prototype manager, disabled by default | ⬜ Root invocation identity unproven | 🧪 Terminal prompt | 🧪 Spawn/release | 🧪 Candidate | 🧪 Candidate | 🧪 Initial mode/model/effort |
| **Gemini CLI `0.60.0`** | 🧪 Model-free ACP preflight only | ⬜ Not offered | ⬜ Not offered | ⬜ Not offered | ⬜ Not offered | ⬜ Not offered | ⬜ No Teamup profile |
| **Antigravity CLI `1.2.9`** | 🧪 Persistent-driver controller | ⬜ Root invocation identity unproven | ⬜ No Teamup delivery profile | 🧪 Controller seam only | ⬜ Not offered | 🧪 Fixture evidence | 🧪 Launch-time model/effort |
| **Grok Build `1.0.41`** | 🧪 Prototype manager, disabled by default | ⬜ Root invocation identity unproven | 🧪 Terminal prompt | 🧪 Spawn/release | 🧪 Candidate | 🧪 Candidate | 🧪 Initial model/effort |
| **Kimi Code `2.0.2`** | 🧪 Prototype manager, disabled by default | ⬜ Root invocation identity unproven | 🧪 Terminal prompt | 🧪 Spawn/release | 🧪 Candidate | 🧪 Candidate | 🧪 Initial model/thinking |
| **Qwen Code `0.24.4`** | 🧪 Prototype manager, disabled by default | ⬜ Root invocation identity unproven | 🧪 Terminal prompt | 🧪 Spawn/release | 🧪 Candidate | 🧪 Candidate | 🧪 Initial model/effort |
| **Pi `0.87.1`** | 🧪 RPC controller and explicit extension | 🧪 Extension room tools | 🧪 Follow-up and queued steer | 🧪 Controller prototype only | ⬜ Not offered | ⬜ Persisted resume needs a live test | 🧪 RPC model/thinking changes |
| **Amp `0.0.1790152370-gb14497`** | 🧪 Project-plugin candidate | 🧪 Root-thread room tools | 🧪 Accepted append and queued steer | ⬜ Deliberately not planned | ⬜ Not offered | ⬜ Not offered | ⬜ Not offered |

Before enabling a candidate for normal use, we need a live test of identity,
attachment, delivery results, process loss, and exact resume. A successful
protocol connection alone is not enough.

## Identity and accounts

A worker's Teamup identity is pinned to the harness-native conversation, not
its nickname, model, effort, process ID, or account label. Changing model or
effort on a supported binding therefore does not create a new room member.

Teamup does not switch provider accounts. Authentication remains in the
harness's user-owned profile. Managed exact resume uses the current harness
authentication and reports native access failures; optional unreadable current
settings do not by themselves prevent resume.

Run `teamup diagnostics` to inspect the tested profiles included in your
installed build. It is read-only and does not start a harness or contact a
provider.
