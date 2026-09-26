# Harness support

This page shows which coding harness features are available in the current
Teamup source and which integrations are still experimental. Support is pinned
to the exact versions below; a similarly named product or a newer executable
is not automatically compatible.

Current conformance platform: **Linux x86-64**. Last updated: **2026-09-25**.

## Legend

- ✅ **Available** — enabled in the normal product path and passed its required
  live conformance gates for the stated behavior.
- ◐ **Conditional** — available only in the stated profile, platform, or with
  weaker semantics; read the cell's qualification.
- 🧪 **Candidate** — implementation or model-free evidence exists, but this is
  not a release-supported path or its exact native live gate is still pending.
- ⬜ **Not offered** — Teamup makes no support claim for this feature.

Symbols always include text so the matrix does not depend on color alone.

## Available harnesses

| Harness | Existing chat (BYOC) | Native delivery | Managed spawn/release | Adopt existing chat | Exact managed reacquire | Model/effort changes |
|---|---|---|---|---|---|---|
| **Codex CLI `0.153.4` / `0.154.0`** | ✅ Room tools and stable root identity | ✅ Queue; managed active-turn steer | ◐ Existing pinned-profile evidence; automated C6 launch gate pending | ✅ Available | ✅ Same conversation and member | ✅ Model and effort |
| **Claude Code `2.1.278` managed**; **`2.1.277` / `2.1.278` / `2.1.280` BYOC** | ✅ Room tools and root-session identity | ◐ Native session message on pinned Linux builds; optional idle-only tmux submit; managed queue | ◐ Existing pinned-profile evidence; automated C6 launch gate pending | ⬜ Not offered | ✅ Same conversation and member | ⬜ No live changes |
| **GitHub Copilot CLI `1.0.86`** | ✅ Project-extension room tools | ✅ BYOC enqueue; managed terminal prompt | ◐ Existing pinned-profile evidence; automated C6 launch gate pending | ✅ Available | ✅ Same conversation and member | ⬜ No live changes advertised by ACP |
| **OpenCode `2.0.10`** | ✅ Persistent project-plugin room tools | ✅ Queue, steer, and interrupt-then-steer | ◐ Existing pinned-profile evidence; automated C6 launch gate pending | ✅ Available | ✅ Same conversation and member | ✅ Model and optional variant while idle |

BYOC means Teamup joins a conversation that the user starts and controls.
Managed support requires the separately installed session-manager plugin;
installing the core alone does not make Teamup own harness processes.

The C6 managed workflow is `teamup install` (session-manager bundle),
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
requires a human decision.

The new automatic path has deterministic tests but has **not** passed its
exact-version end-to-end native gate. The locally installed Codex, Claude,
and OpenCode versions differ from their pinned adapter versions; the exact
Copilot gate has not yet run. Existing pinned-profile evidence does not prove
that unattended C6 setup works on a different version or without harness
trust. In particular, Claude exact-conversation enrollment remains unsupported
and fails before native effect.

The delivery methods have deliberately different success boundaries:

- Codex: `codex/queue-message`; managed bindings may also advertise
  `codex/steer`.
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
| **Cursor CLI `2026.09.18-9a7762b`** | 🧪 Fixture-complete manager, service-disabled | ⬜ Root invocation identity unproven | 🧪 Terminal prompt | 🧪 Spawn/release | 🧪 Candidate | 🧪 Candidate | 🧪 Initial mode/model/effort |
| **Gemini CLI `0.60.0`** | 🧪 Model-free ACP preflight only | ⬜ Not offered | ⬜ Not offered | ⬜ Not offered | ⬜ Not offered | ⬜ Not offered | ⬜ No Teamup profile |
| **Antigravity CLI `1.2.9`** | 🧪 Persistent-driver controller | ⬜ Root invocation identity unproven | ⬜ No Teamup delivery profile | 🧪 Controller seam only | ⬜ Not offered | 🧪 Fixture evidence | 🧪 Launch-time model/effort |
| **Grok Build `1.0.41`** | 🧪 Fixture-complete manager, service-disabled | ⬜ Root invocation identity unproven | 🧪 Terminal prompt | 🧪 Spawn/release | 🧪 Candidate | 🧪 Candidate | 🧪 Initial model/effort |
| **Kimi Code `2.0.2`** | 🧪 Fixture-complete manager, service-disabled | ⬜ Root invocation identity unproven | 🧪 Terminal prompt | 🧪 Spawn/release | 🧪 Candidate | 🧪 Candidate | 🧪 Initial model/thinking |
| **Qwen Code `0.24.4`** | 🧪 Fixture-complete manager, service-disabled | ⬜ Root invocation identity unproven | 🧪 Terminal prompt | 🧪 Spawn/release | 🧪 Candidate | 🧪 Candidate | 🧪 Initial model/effort |
| **Pi `0.87.1`** | 🧪 RPC controller and explicit extension | 🧪 Extension room tools | 🧪 Follow-up and queued steer | 🧪 Controller seam only | ⬜ Not offered | ⬜ Persisted resume needs a live gate | 🧪 RPC model/thinking changes |
| **Amp `0.0.1790152370-gb14497`** | 🧪 Project-plugin candidate | 🧪 Root-thread room tools | 🧪 Accepted append and queued steer | ⬜ Deliberately not planned | ⬜ Not offered | ⬜ Not offered | ⬜ Not offered |

Promotion requires authenticated live evidence that identity, attachment,
delivery receipts, process loss, and exact resume behave as the fixture expects.
Teamup does not enable a candidate merely because its protocol handshake works.

## Identity and accounts

A worker's Teamup identity is pinned to the harness-native conversation, not
its nickname, model, effort, process ID, or account label. Changing model or
effort on a supported binding therefore does not create a new room member.

Teamup currently does not switch provider accounts. Authentication remains in
the harness's user-owned profile, and a detected account-context drift fails
closed where the harness exposes enough evidence.

Run `teamup diagnostics` to inspect the exact profiles compiled into your
installed build. It is read-only and does not start a harness or contact a
provider.

Detailed implementation evidence and promotion gates are maintained locally
and are not distributed with this repository.
