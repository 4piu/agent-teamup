# Fake Codex App Server

This is an independent, standard-library-only fixture for the Codex `0.153.4`
App Server surface used by the R7A session manager. It imports no Teamup package
and never invokes a provider or reads a real Codex home.

The fixture implements newline-delimited JSON-RPC 2.0 over stdin/stdout:

- `initialize`
- `thread/start`
- exact-ID `thread/resume`
- `thread/read`
- `turn/start`
- `turn/steer`
- `turn/interrupt`

It returns the v2 thread/turn shapes needed by the manager and emits
`thread/started`, `turn/started`, `item/started`, `item/completed`, and
`turn/completed` notifications on the normal path. A zero-turn root is
provisional. It becomes resumable only when a `turn_durable` event records the
client-correlated user item. Reusing `clientUserMessageId` creates another turn;
the field is deliberately not treated as an idempotency key.

## Run

```sh
mkdir -m 700 /tmp/teamup-fake-codex
go run . --state-dir /tmp/teamup-fake-codex
```

`--state-dir` must be absolute, owned by the current user, and mode `0700`.
The append-only `ledger.ndjson`, serialization lock, and per-thread writer locks
are mode `0600`. Kernel file locks make a second process's exact resume fail
with the pinned `-32600` active-writer error until the owner exits, including
after an ungraceful process death.

## Fault scenarios

Pass an absolute, owner-controlled, non-group/world-writable JSON file with
`--scenario`. Actions are selected by the global occurrence of each method in
the shared ledger; omitted or exhausted lists take the normal path.
When launched as `app-server`, the fixture also discovers
`$CODEX_HOME/scenario.json`; this is the deterministic path used when a plugin
host intentionally filters arbitrary environment variables.

```json
{
  "version": 1,
  "methods": {
    "thread/start": ["ok"],
    "thread/resume": ["busy", "ok"],
    "turn/start": ["exit_after_accept", "complete_lost_response"]
  }
}
```

Supported actions:

| Method | Actions |
|---|---|
| `thread/start` | `ok`, `error_before_effect`, `invalid_params`, `exit_before_effect`, `exit_after_effect` |
| `thread/resume` | `ok`, `error_before_effect`, `invalid_params`, `exit_before_effect`, `busy`, `exit_after_load` |
| `thread/read` | `ok`, `error`, `not_loaded`, `exit_before_response`, `complete_before_response`, `complete_after_response` |
| `turn/start` | `complete`, `fail_before_effect`, `invalid_params`, `exit_before_effect`, `accept_nondurable`, `exit_after_accept`, `durable_working`, `exit_after_durable`, `complete_lost_response` |
| `turn/steer` | `ok`, `complete`, `error_before_effect`, `invalid_params`, `exit_before_effect`, `exit_after_effect`, `invalid_response`, `wrong_response` |
| `turn/interrupt` | `ok`, `error_before_effect`, `invalid_params`, `exit_before_effect`, `exit_after_effect`, `invalid_response`, `missing_notification`, `completed_notification` |

Every `exit_*` and `complete_lost_response` action terminates immediately with
status 86 and intentionally writes no JSON-RPC response. The ledger still
captures the exact phase reached. `accept_nondurable` returns an accepted turn
but does not expose a durable item; `durable_working` exposes correlation while
leaving the turn active. These distinctions let black-box tests verify
definite-no-effect, uncertain, reconciliation, idle-release, and crash paths
without special Teamup APIs.

The test-only `turn/steer: complete` action returns the exact accepted-turn
receipt and then completes that same active turn. It lets black-box tests steer
a manager onboarding turn and allow the otherwise-blocked spawn operation to
finish; it is not a production harness behavior assumption.

The ledger is test evidence, not an API that production manager code may read.
Manager conformance must derive outcomes through App Server responses and
ordinary process behavior, just as it does with the real harness.

## Queue command

The same binary implements the pinned connector boundary:

```sh
CODEX_HOME=/tmp/teamup-fake-codex \
  ./fixture-codex-app-server queue --thread UUID --message TEXT
```

It accepts only a durable fixture thread, records `queue_started` and
`queue_accepted`, and prints the exact success receipt consumed by the Codex
connector. For a deterministic release race, an owner-created
`$CODEX_HOME/block-queue` file holds the command after `queue_started` until
`$CODEX_HOME/release-queue` appears or the caller cancels the process. These
files are fixture controls and are not part of any Teamup production surface.
