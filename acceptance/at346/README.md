# AT-346 acceptance

## Changelog

- 2026-11-29: adds A-2 (complete OpenCode model list, MC-1).
- 2026-11-29: first case list and A-1.

Frozen spec: `dev-notes/implementation/2026-11-29-at346-opencode-model-refused-contract-claude.md`
(base main 956af8e4). Tester-owned sources; no product changes.

## Case list (plain English)

| Case | Rules | What happens | Pass when |
| --- | --- | --- | --- |
| A-1a | OQ-2 | A managed OpenCode worker is created on a pay-as-you-go OpenCode model the owner's account has no credit for, and runs idle. One message is sent to it. | The worker becomes `needs_you`. Its reason starts `OpenCode refused the model <that model>: `, carries OpenCode's own message (Insufficient balance … pay-as-you-go), ends `Change the model, then press Start.`, and is at most 500 characters of message. It is not `limited`, and shows no reset time. |
| A-1b | OQ-2 | The worker is left alone for 20 s after the refusal. | No further launch and no further native prompt after the first; state stays `needs_you`. |
| A-1c | OQ-2 | Same moment. | The message is not marked seen for the worker (the connector keeps the mail). |
| A-1d | OQ-3 | Start with the same model, unchanged. | It ends in `needs_you` with the same reason again; mail still unseen. |
| A-1e | OQ-3 | Change model (shipping page route) to an OpenCode Go model, then Start. | `running · idle`; the mail lands (seen by the worker); the model on the row is the new one. |

| A-2 | MC-1 | On a scratch room, the session manager starts and the host reports OpenCode's models for the first time (what Add agent offers). | That first report, and the one five seconds later, include every `opencode-go/` model `opencode models` lists on the same machine (31 today). No model turn is sent. |

Minimum real model calls (A-1 only; A-2 sends none): one refused turn, one repeated refused turn (A-1d),
one answered turn on the Go model (A-1e). Mail text asks for one word.

U-1..U-3 are developer unit cases and not repeated here. The conformance run at
landing covers the new class string.

## Running

`FU_BINARY` must be an absolute exact build, `FU_EXPECTED_SHA256` its SHA-256,
`FU_SCRATCH` an owned short disk-backed folder. The case uses a private copy of
the owner's OpenCode app database (SQLite backup, read-only source), removed
afterwards; credentials are never logged. Set `AT346_MODEL` to force the
refused model (default: the first listed `opencode/` model, preferring
`opencode/glm-5.3`, the model in the recorded report).

```sh
go test -tags 'acceptance p6one' -count=1 -timeout 8m -v -run '^TestAT346' ./acceptance/followup
```
