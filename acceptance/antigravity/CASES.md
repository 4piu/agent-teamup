# AT-345 slice 1 acceptance cases

## Changelog

- 2026-11-29: record the final eight-task grant, clarified disabled Effort oracle, and focused page acceptance scope. Native cancellation is supplemented by a model-free actual-room receipt assertion in A-1.

- 2026-11-29: add executable model-free A-1/A-9 real-room/browser route; incorporate Alice's e20c827 A-4 model ruling; no run permission received.
- 2026-11-29: initial tester case list at base `956af8e4cedf4852ff50e8f9f941bb8a9f4db8ea`; execution held pending Dave's fail-before grant. A-4's model exception was subsequently confirmed by Alice at e20c827.

## Authority and scope

Contract: `dev-notes/implementation/2026-11-29-at345-antigravity-managed-contract-claude.md`.
Wire: `dev-notes/implementation/interfaces/at345.yaml`.
Native evidence: `dev-notes/experiments/2026-11-29-antigravity-probe-gil.md`, especially Managed ACP and CLI follow-up and Project-scope and interactive payload follow-up.

Tess owns A-1 through A-9. Theo owns M-1, the separate pre-install migration rehearsal. S-1 needs separate install authorization. This list grants no live-room action.

## Plain-English cases

| Case | User journey and pass oracle | Contract rules |
|---|---|---|
| A-1 | In a scratch room with the real host and core and a model-free fake `agy`, create an Antigravity worker and send it one mail. The fake asks permission before calling Teamup's actual stdio `send` tool; Teamup selects allow-once without human input, the reply appears from that worker in the room, and the worker reaches `running` / `idle`. Delivery begins after the connector's successful `tools/list`, and the landing's trace contains `Antigravity asked to run a tool; Teamup allowed it once.` | AG-3, AG-5, AG-7, AG-8, AG-9 |
| A-2 | In another scratch room, create a worker using the owner's installed, signed-in `agy` and `gemini-3.8-flash-low`; send one mail asking it to reply through Teamup. Its tool reply arrives without anyone approving a tool; the card shows activity during the turn, then `running` / `idle`, reported context, and usage windows labelled with their groups. | AG-5, AG-7, AG-8, AG-9, AG-12, AG-13, AG-15 |
| A-3 | Give A-2's worker one long task and use Stop current task after that prompt starts. The native prompt ends with `cancelled`, the worker returns to `running` / `idle`, and that mail is recorded as delivered. | AG-10, AG-9 |
| A-4 | While A-2's worker is idle, change its model to `gemini-3.8-flash-medium`, then send one mail requesting a Teamup reply. The change command finishes `done`, the card reports that exact new model ID, and the next turn replies through Teamup. | AG-11; Alice e20c827 confirms the medium target |
| A-5 | Restart only this scratch room's session manager, retaining A-2's worker. It reconnects on the same `antigravity:<uuid>` subject and answers the next mail through Teamup. | AG-7 |
| A-6 | Make a conversation with the owner's own `agy` in this scratch project's folder. Add existing lists it; adopting it succeeds, preserves its conversation ID and folder, and shows the model the native app reports. | AG-4, AG-6, AG-11 |
| A-7 | Start an existing Antigravity worker with the real app isolated in a disposable home containing no credential. The worker becomes `needs_you` and shows exactly `Sign in to Antigravity on this machine, then press Start.` No `-p /usage` process runs during this failed Start. | AG-7, AG-16 |
| A-8 | Remove A-2's worker with the delete option. The command finishes successfully, the managed process is stopped, and a fresh native `agy conversations list` no longer contains that exact conversation ID. | AG-17 |
| A-9 | With an Antigravity host connected, open Create agent and Add existing on desktop and phone. The app is named `Antigravity`, the Create model choices are the native full IDs in reported order, and Effort is disabled with its sole option Not offered by this model; the Create request carries no effort. Check text, accessibility and layout bounds at 1440, 900 and 390 px in light and dark, including the dialog and its menus. | Interfaces: screens; AG-2; AGENTS §5 |

## Execution and observation method

Use the maintained acceptance scratch-room builder and actual installed core,
session-manager and Web UI processes. Use the tested head's committed shipping
assets unchanged. No adapter unit test, fake host capability report, mocked
worker command or bare ACP echo substitutes for a passing acceptance case.
A browser-only wire fixture may supplement A-9, but its result is caller
coverage; the connected real-host path is the acceptance oracle.

Each action is performed by Tess through an operator session in the scratch
room. Confirm that the session can create/remove workers, issue commands and
restart that scratch host before starting. Mail comes from a separate human
session in the same room. No tool sends test mail to the live Teamup room.

### A-1: model-free dry run

The fake executable implements `--version`, `models`, `acp`, `-p /usage` and
`conversations clean --yes <id>` using the recorded native shapes. Session
creation persists a UUID across the temporary Create process and subsequent
Start process; Create sends no prompt. Load returns the recorded nested
`models`, `modes` and `configOptions` structure. The fake advertises auto mode
and full low/medium model IDs, emits native-shaped activity/context updates,
and handles prompt termination.

On load, the fake launches the supplied stdio MCP server using its supplied
arguments and environment. It initializes that actual connector and lists its
tools, asks the host an ACP permission request with an `allow_once` option,
then invokes the actual Teamup `send` tool. It must not write a room reply
through an operator API or fixture shortcut. Record connector discovery and
delivery ordering and verify the room reply's sender and content. A status
read precedes the fake's send, following the tool's room instructions. Do not
put a fake Teamup MCP server on this route.

### A-2 through A-8: one shared native lifecycle

A-2, A-3, A-4, A-5 and A-8 share one worker and conversation in that order;
A-6 uses one additional native conversation and worker. A-7 has its own
credential-free home and scratch host. Run these cases serially because they
share native conversation state and account quota. Model-free A-1 and the
browser matrix may be isolated independently when Dave permits their runs.

Use the owner's signed-in app from the scratch folder for the normal native
cases. Do not install hooks, edit user settings, attach to a running worker,
or copy a credential for convenience. A-7 points all app/home/config locations
at the disposable home and hides inherited credential/keyring access; the
owner's credential remains untouched. Retain an invocation record proving
that the signed-out Start never starts the usage command. A zero usage-window
report alone does not prove that absence.

Choose `gemini-3.8-flash-low` explicitly rather than accepting an app default.
Alice's e20c827 ruling confirms A-4's `medium` target. Switch back to low
through Change model while idle before A-5, without sending an extra mail
for the switch. Do not silently substitute another model if one is unavailable.

Budget: four deliberate mail tasks in the shared lifecycle: A-2's reply, A-3's cancellable task,
A-4's reply and A-5's post-restart reply. Dave authorized one repeated A-2 after
the limits-field method correction, and two A-6 setup prompts and one final native A-3 delivery-receipt task (eight total, each extra task separately authorized). No additional model task is authorized.
Alice ruled a person's discoverable conversation has a prompt: A-6 uses one
READY reply at gemini-3.8-flash-low, then adopts that exact ID. Create, listing,
loading, usage and deleting do not need model inference. Record unavoidable
host onboarding prompts separately from those four tasks. Do not run an
extra print-mode prompt, exploratory model turn or model benchmark. Record
model IDs, native session IDs, observable quota before/after, and the actual
prompt count. Do not manufacture a real limit hit for AG-14.

For A-3, observe prompt dispatch before pressing Stop; retain the cancellation
response and message delivery/read state. A task that finishes before Stop
establishes its condition is an unestablished precondition, not a pass and
not permission to retry. For A-5, compare native session IDs before and after
the scratch-host restart; a replacement conversation cannot pass. For A-6,
read the app's own current model rather than assuming the template's model.

### A-9: browser and visual evidence

Inspect the Add agent flow through the real Web UI proxy. Read exact model
option values and visible app text; confirm Effort is disabled with its sole option “Not offered by this model”
and the Create request carries no effort (Alice notes 07b3526).
Exercise both create and adopt states without extra model tasks. Run the
batch's cases with the existing accessibility and `boundsFindings` checks,
at the three widths and two themes. Keep the fixed screenshots required by
AGENTS §3 for Alice's visual review. Do not rebaseline screenshots.

This batch uses the focused A-9 matrix with bounds and accessibility on both dialogs. The combined install browser suite and screenshot catalog are separately scheduled by the delivery/design PMs under AGENTS §5. Preserve all original reports.

## Go-only A-1 grant and command

Dave's `msg_y96tcdrfx11yzt712k3zvfzknc` permits A-1 once when load is below 4
and no browser run is active; stop above load 8. A-2 through A-8 on main are
recorded as blocked at its missing adapter, without native/model calls. A-9
needs a later explicit scheduling grant; ask Dave after 08:45Z.

`acceptance/followup/antigravity_test.go` uses the maintained scratch-room
builder and the same fake for A-1 without launching any browser.
`run-go.py` builds the core then invokes only that acceptance case, checks
reservation/resources, and retains command/base/tester-head logs.
After a fresh start-condition check, use new scratch/evidence paths:

```sh
python3 acceptance/antigravity/run-go.py --head <full-tester-head> --base <exact-main-head> \
  --scratch /home/foo/Documents/Project/teamup-work/scratch/at345/tess-a1-main \
  --evidence /home/foo/Documents/Project/teamup-work/logs/at345/tess/a1-main
```

## Prepared model-free browser command

`fake-agy.py`, `antigravity.real.case.ts` and
`playwright.antigravity.config.ts` implement the real-host A-1 and the A-9
width/theme matrix. `run-browser.py` builds real binaries without rebuilding
shipping page assets and runs these cases in the pinned Playwright container.
It disables the other native apps and uses no account or model. A-2 through
A-8 remain the native lifecycle recipe above; they are not implemented by
this model-free runner.

After Dave grants execution, create the parent directories under the assigned
logs/scratch roots, commit the tester files, and run from the tester worktree:

```sh
python3 acceptance/antigravity/run-browser.py --head <full-tester-head> \
  --scratch /home/foo/Documents/Project/teamup-work/scratch/at345/tess-fail-before \
  --evidence /home/foo/Documents/Project/teamup-work/logs/at345/tess/fail-before \
  --node-modules /home/foo/Documents/Project/agent-teamup/plugins/webui/node_modules
```

The tester head consists of the assigned exact base plus tester-only commits;
the logs identify that full head and the retained case list identifies the
product base. Use new evidence/scratch names for candidate acceptance. A
syntax parse is not a test result. Current validation consists only of Python
and TypeScript syntax parses and `git diff --check`; all runtime oracles remain
unproven.

## Fail-before evidence and execution hold history

Dave's assignment `msg_wsaqcr08x0bmzjncfgtxyv70n8` explicitly holds every heavy
run until he confirms the fail-before window. Preparing and committing this
list does not establish failure on main. No A-case is presently marked run,
failed, accepted or waived.

After the grant, use exact base
`956af8e4cedf4852ff50e8f9f941bb8a9f4db8ea` with only the committed tester
overlay. For each executed command, begin its retained log with the complete
command, product SHA, tester SHA, runtime inputs and retry count (zero).
Preserve the first assertion, raw output and trace. Check disk ≥5 GB,
available memory ≥4 GB and load <12 before launching; use owned scratch
ports and homes and never shared port 4179.

Distinguish a product failure from a setup failure. Main's missing Antigravity
adapter may prevent the native lifecycle from reaching later steps: record
that first observed rejection and mark dependent cases `blocked by missing
adapter`; do not report it as independent observation of cancellation,
model switching, restart, sign-out or deletion failures. Any new screen that
cannot be exercised on main records its assertions here and runs on the
first build, as the testing protocol permits. An unrun or unreachable case
remains pending until its actual oracle is observed.

Evidence goes under `teamup-work/logs/at345/tess/`, with separate fail-before
and candidate manifests. A manifest records each case's result, prerequisites,
first failing assertion, exclusion, exact command/head and cleanup result.
Review, acceptance, landing and install remain separate decisions.

Cleanup: no test process, room, native conversation or temporary credential
has been created for this case-list checkpoint. Retain `test-at345` and this
committed list for executable cases, fail-before proof and acceptance fixes;
remove the worktree/branch when Dave assigns cleanup at landing. Retain test
evidence until the authorized installation passes its live smoke.
