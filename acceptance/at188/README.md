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
| Recover without inventing settings | `TestConnectorsCanStartBeforeServerWithoutInventingSettings`, `TestUnavailableRunningServerNeverFallsBackToSaved`, `TestReadDuringRestartHasSafeGenerationOutcome` |
| Resolve simultaneous owner work truthfully | `TestConcurrentCLISettersAndLifecycleOwnership`; independent CLI writers, saved/effective separation and lifecycle exclusion from revision |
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
| `wake_retry_min_ms`, `wake_retry_max_ms` | Carry/display/revision; failed-native-turn backoff timing remains an acceptance exclusion, not a fabricated model-free turn |
| `idle_timeout_ms` | Passive inspection does not prevent real server idle stop; concurrent setter remains pending until start |
| `max_message_bytes` | Existing admitted large bodies survive lower admission bound; new post-restart admission visibly refuses them |
| `max_tool_result_bytes` | All four existing connector/plugin processes must retain old budget until restart and acquire new budget after; durable rendering uses new policy |
| `max_attachment_bytes`, `max_message_attachments` | Existing `/limits` shape and old/pending/new values; actual attachment streaming/count boundary remains excluded |
| `excerpt_bytes` | Exact pending/committed bootstrap and settings values; separate history excerpt-length timing remains excluded |
| `normal_delay_ms`, `low_delay_ms`, `amend_ms`, `max_amendments` | Snapshot carry/display/revision; fixtures seed low mail without native wake calls; detailed scheduling/batching timing remains excluded |
| `service_change_rate_per_s`, `service_change_burst`, `event_batch_window_ms` | Snapshot carry/display/revision; service change admission and SSE event timing remain excluded |

Lifecycle ownership is separate: `dormant_probe_interval_ms` has its own saved
display and concurrent CLI write; `on_demand` is disabled while connectors start
before the server; `agents_after_server_restart` is written through its existing
CLI surface. All three are absent from room hash/values. Exact invalid dormant
interval warning/cadence and actual managed-worker stop policy are not proven.
`format_version` is metadata, not a room or lifecycle setting. Manager-plugin
configuration is not changed by this suite.

## Limits of this stage

Baseline execution proves only the reached early-application assertions;
post-restart and other candidate-only assertions are not acceptance passes.
`TestReadDuringRestartHasSafeGenerationOutcome` forces a transport failure
while an old request is pending: permitted outcomes are visible failure or a
successful retry under the new bound. It does not gate an already-served old
response until after a newer session commits; that stronger deterministic
immutable-operation-snapshot race still needs a real-server fault-proxy case.
Malformed/missing/mismatched bootstrap fault injection remains unimplemented.

Same-field ordering, killed setter, manual-edit races, attachment streaming,
realistic larger histories, forwarded network fault injection and expired trust
are not implied by the implemented cases. Actual native apps and model-backed
wakes, live state, install/migration and live smoke are excluded. UI layouts,
desktop/phone screen cases do not apply under the frozen no-screen scope;
15-minute CLI/connector exploratory acceptance remains required on the exact
reviewed candidate. Any remaining acceptance exclusion needs explicit owner
acceptance before a final pass; this file does not waive an original oracle.
