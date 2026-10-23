# Independent project-settings acceptance

Tester-owned tests for the six use-case outcome groups. Product base:
`f674f0e803bf2efcc03bf2e405db1e547c7519a7`; frozen AT-188 A1–A3.
The original independent case list stays unchanged in the assigned evidence
directory. These tests do not implement settings behavior.

Use exact scratch builds, not live installed executables:

```
AT188_BINARY=/absolute/scratch/teamup-core \
AT188_MANAGER_BINARY=/absolute/scratch/teamup \
AT188_LOG=/home/foo/teamup-logs/settings-owner/acceptance/fresh-baseline.log \
bash acceptance/at188/run-baseline.sh
```

The default filter is the first fail-before case only. Candidate acceptance
uses `AT188_FILTER='.'` on the exact reviewed build under a new explicit heavy
slot. Do not run other suites through this script. Each command is bounded by
15 minutes and logs its command and tester commit. The caller must record the
candidate's product commit/build provenance separately when it is no longer
the named baseline; the script's product-base label is provenance, not a claim
that an arbitrary supplied executable matches it.

Fixtures use a real scratch server/store/CLI and the installed shipping Teamup
connectors/plugins. Only native host endpoints are controlled: Claude's native
socket, Codex's rollout/queue, OpenCode's plugin context and Copilot's native
extension SDK/session. They make no provider calls, copy no credentials, and
are not proof of actual native-app lifecycle behavior. OpenCode/Copilot fixture
patterns were adapted from independently owned AT-185 tester helpers, without
importing that feature's expected wake content.

## Outcome matrix

| Independent group | Permanent automated cases |
|---|---|
| Know what the whole room uses | `TestInspectionCarriesAllFieldsWithoutApplyingSavedEdits`, `TestBootstrapCarriesExactEffectiveSnapshot`; exact 24-field inventory, canonical revision, CLI/authenticated route/bootstrap agreement and separate lifecycle display |
| Save now, apply at the stated boundary | `TestExistingConnectorKeepsEffectiveBudgetUntilRestart` on all four families; existing process and 30 admitted durable entries, before edit/pending/restarted budgets; `TestDurableAdmissionAndLimitsAcrossRestart` |
| Reject invalid/incomplete state as a whole | `TestInvalidMissingAndUnreadableSavedFiles`; running room remains usable, no partial invalid values, missing resolves defaults, refused start versus repaired start |
| Recover without inventing settings | Startup/unavailable/interrupted-read cases, stronger already-served-response and bootstrap-fault cases in `fault_proxy_test.go`, dormant malformed-field recovery in `behavior_test.go` |
| Resolve simultaneous owner work truthfully | Different-field CLI writers, `TestSameFieldAndKilledCLIWriterLeaveAWholeSavedVersion`, `TestManualPartialFileFailsStartWithoutResetAndRepairs` |
| Preserve real work and policy under load | Four-family 30-entry durable backlog with paging-budget change, retained admissions/acknowledgment; admission lowered after restart; interrupted read recovery; `TestPassiveInspectionDoesNotStartOrKeepServerAlive` |

## Field and ownership map

Every room row is covered by the exact 24-field carry/display/hash/pending
matrix and by the full bootstrap equality assertion. The extra oracle column
states the runtime coverage actually present; it is not a claim that merely
displaying a value proves its consumer's timing.

| Room fields | Runtime oracle / applicability |
|---|---|
| `watch_inline_observation_ms`, `watch_decision_deadline_ms` | No current runtime consumer; carry/display/revision only |
| `jobs_running_per_owner`, `jobs_running_per_room`, `job_retention_hours` | No current runtime consumer; no invented job/retention behavior |
| `notice_budget_per_owner` | No current runtime consumer; carry/display/revision only |
| `recovery_backoff_min_ms`, `recovery_backoff_max_ms`, `operation_queue_capacity` | No current runtime consumer; carry/display/revision only |
| `wake_retry_min_ms`, `wake_retry_max_ms` | `retry_test.go`: real managed connector/core/manager plus existing model-free failed-turn host; published `retry_at - observed_at` proves pending/restarted minimum and maximum without minute-long sleeps |
| `idle_timeout_ms` | Passive inspection does not prevent real server idle stop; concurrent setter remains pending until start |
| `max_message_bytes` | Existing admitted large bodies survive lower admission bound; new post-restart admission visibly refuses them |
| `max_tool_result_bytes` | All four existing connector/plugin processes must retain old budget until restart and acquire new budget after; durable rendering uses new policy |
| `max_attachment_bytes`, `max_message_attachments` | Existing `/limits` shape and old/pending/new values; actual attachment streaming/count boundary remains excluded |
| `excerpt_bytes` | Four-family real connector presentation: a middle marker survives a pending edit, is excerpted after restart, and remains available through whole-message reading |
| `normal_delay_ms`, `low_delay_ms`, `amend_ms`, `max_amendments` | Snapshot carry/display/revision; fixtures seed low mail without native wake calls; detailed scheduling/batching timing remains excluded |
| `service_change_rate_per_s`, `service_change_burst`, `event_batch_window_ms` | Snapshot carry/display/revision; service change admission and SSE event timing remain excluded |

Lifecycle ownership is separate: `dormant_probe_interval_ms` has its own saved
display and concurrent CLI write; `on_demand` is disabled while connectors start
before the server; `agents_after_server_restart` is written through its existing
CLI surface. All three are absent from room hash/values. Invalid dormant
warning/cadence/recovery now have a case; actual managed-worker stop policy
is not newly specified by this card.
`format_version` is metadata, not a room or lifecycle setting. Manager-plugin
configuration behavior is unchanged. The managed retry fixture supplies only
disposable native-host profiles in its own scratch bundle/configuration.

## Limits of this stage

Baseline execution proves only the reached early-application assertions;
post-restart and other candidate-only assertions are not acceptance passes.
The stronger `TestServedOldResponseKeepsItsImmutableSettingsAfterNewCommit`
buffers a complete successful generation-N body, waits for a new-generation
live-events request using a freshly bootstrapped handle, then releases N.
Success must render with N's budget; a clean visible safe failure is permitted.
The next ordinary read must use N+1. Bootstrap arrival alone is not considered
proof of a committed session.

`TestFaultedBootstrapNeverSucceedsWithOldOrDefaultSettings` corrupts genuine
bootstrap responses: missing, malformed, matching-hash/out-of-range values and
hash mismatch. It requires the exact frozen error, no old-message success,
no live-events request on a corrupted snapshot's handle, and recovery afterward.

The fault topology places a proxy at the same validated abstract endpoint in
a network namespace, with a pathname Unix relay to the real upstream core.
Descriptor, peer UID and health checks stay enabled. There is no product seam
or product flag. `TestFaultProxyTopologyPreflight` is the bounded fixture check
for the next execution grant; it has not run. Unsupported namespace/relay
capability is a fixture blocker, never a skip or acceptance pass.

Fault cases retain their entire private scratch evidence directory on both
success and failure. Connector stderr, proxy-child stderr and `wire.ndjson`
therefore survive after all registered connector/proxy/namespace/server cleanup
has run. Retaining files does not retain processes. Ordinary passing non-fault
rooms keep their existing disposable cleanup; full gate logs remain outside
the scratch room. No green topology rerun is needed solely to exercise retention.

Same-field writers, complete-old-or-new killed writes and partial manual start
refusal now have cases. No stronger manual-editor concurrency promise is added.
Dormant waits are observed through Linux file-open events, with loose tolerance
around the existing compiled two-second interval, not the prior 250ms value.
The exact warning must reach the native host through its status result or
connector stderr; repair/start must recover the same process. Actual native-app
UI display of that warning is not claimed by this model-free test.

The other PM narrowed server-only scheduling/batching/service-change/SSE and
attachment-streaming timing out of this follow-up: these already had startup
ownership. Their rows above describe carry/API coverage; candidate developer
units and independent source review must confirm ownership. They are not new
behavior claims or owner exclusions for unrelated timing suites.

Managed retry cases also need exact absolute `AT188_SESSION_MANAGER_BINARY`
and `AT188_CODEX_FIXTURE_BINARY` artifacts for the candidate's manager and
existing public native fixture. Only that fixture simulates failed native
turns; no real model is involved. Its ledger stays under the scratch root.

Follow-up cases are static/compile-checked only, not fixture-validated or
acceptance-passed. Larger-history/network/trust exploration is not implied.
Actual native apps/models, live state, installs and migrations remain excluded.
No screen changed; the required 15-minute CLI/connector exploration still runs
on the exact reviewed candidate. Original independent case oracles are unchanged.
