# Harness support

This page shows which coding harness features are available in the current
Teamup source and which integrations are still experimental. The versions
below are tested examples, not an allowlist. Teamup checks the behavior it
needs and reports compatibility problems when it encounters them.

Current tested platform: **Linux x86-64**. Last updated: **2026-09-30**.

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

| Harness | Existing chat (BYOC) | Native delivery | Managed spawn/release | Pause / Stop task | Adopt existing chat | Exact managed reacquire | Model/effort changes |
|---|---|---|---|---|---|---|---|
| **Codex CLI `0.153.4` / `0.154.0` / `0.155.0-alpha.16.3`** | ✅ Room tools and stable root identity | ✅ BYOC queue; managed queue, idle start-turn, and active-turn steer | ✅ Live spawn, release, and reacquire | ◐ Native managed Pause/Stop/Resume tested; Web UI busy Stop not tested | ✅ Same conversation and room member | ✅ Same managed conversation and member, including after manager crash on `0.155.0-alpha.16.3` | ✅ Model and effort |
| **Claude Code `2.1.281` managed**; **`2.1.277` / `2.1.278` / `2.1.280` existing chats** | ✅ Room tools and root-session identity | ◐ Native session message on tested Linux versions; optional idle-only tmux submit; managed queue | ✅ Live spawn, release, and reacquire on `2.1.281` | ◐ Pause implemented; live Pause test pending; Stop task not offered | ⬜ Not offered | ✅ Same conversation and member | ⬜ No live changes |
| **GitHub Copilot CLI `1.0.86`** | ✅ Project-extension room tools | ✅ Existing-chat enqueue; managed terminal prompt | ✅ Live spawn, release, and reacquire | ⬜ Neither offered | ✅ Available | ✅ Same conversation and member | ⬜ No live changes advertised by ACP |
| **OpenCode `2.0.10`** | ✅ Persistent project-plugin room tools | ✅ Queue, steer, and interrupt-then-steer | ◐ Automatic first launch still needs a live test | ⬜ Neither offered | ✅ Available | ✅ Same conversation and member | ✅ Model and optional variant while idle |

BYOC means Teamup joins a conversation that the user starts and controls.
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

The automatic managed setup has local tests and disposable live checks for
Codex, Claude, and Copilot, but not yet for every harness installation. With
Codex CLI `0.155.0-alpha.16.3` and a managed `gpt-5.6-luna`/low profile, a
disposable real-core Web UI check confirmed that an idle room send starts a
turn on the pinned conversation and that Pause/release works. The test room,
native home, and processes were removed afterward. The native managed
Pause/Stop/Resume sequence also passes with a test delivery fence. Busy Stop
through the Web UI still needs a live check; Claude Pause also remains
untested.
A harness may still ask you to trust its project configuration. Claude cannot
yet adopt an existing conversation; Teamup rejects that request before starting native
work. After its BYOC connector disconnects, enrolling the exact same Codex
conversation for managed control retains its room member.

The delivery methods have deliberately different success boundaries:

- Codex BYOC advertises `codex/queue-message` only. Managed Codex additionally
  advertises `codex/start-turn` for an idle conversation and `codex/steer` for
  an active turn. Queue success means deferred admission; it does not start a
  task. Start-turn succeeds when Codex accepts a new turn and returns its turn
  ID; it does not mean the task finished. A busy rejection is a definite
  failure. If the result is ambiguous after the call may have taken effect,
  Teamup reports `outcome_unknown` and does not retry automatically. These
  methods are explicit choices and never fall back to one another.
- Claude: `claude/session-message`, optional
  `claude/compatibility-submit`, or managed `claude/queue-message`.
- Copilot: `copilot/enqueue-message` for BYOC and
  `copilot/execute-prompt` for managed sessions.
- OpenCode: `opencode/queue-message`, `opencode/steer-message`, and
  `opencode/interrupt-and-steer`.

Teamup never silently falls back from one delivery method to another. A method
is successful only at its documented native boundary; uncertain post-effect
loss is reported as `outcome_unknown` rather than retried.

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

Teamup currently does not switch provider accounts. Authentication remains in
the harness's user-owned profile, and a detected account-context drift fails
closed where the harness exposes enough evidence.

Run `teamup diagnostics` to inspect the tested profiles included in your
installed build. It is read-only and does not start a harness or contact a
provider.
