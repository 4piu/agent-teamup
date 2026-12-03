# AT-459 idle reminder acceptance

Spec: `dev-notes/implementation/at459-idle-reminder.md`, including the
host clarification `443b85f` and the I-4/I-5 ruling `df4d63b`.

| Case | Journey | Evidence |
| --- | --- | --- |
| A-1 | A managed worker reports running and idle with zero background work. Admit a request a minute later. Advance to the last millisecond before each threshold, then cross it. Advance another hour, short of the real deadline. | Exactly one private reminder to the worker at 15 minutes from admission and exactly one private notice to the sender 5 minutes later, with the specified text, UTC deadline, and message reference. No further mail. The original receipt row is identical. |
| A-2 | Admit a request, report running and idle with two background tasks, advance one hour, then report zero. | Nothing during the hour. The first reminder arrives 15 minutes from the zero report. |
| A-3 | After the reminder, report busy for two minutes. Then return to idle, once without replying and once after replying while busy. Check just before and at five minutes from the reminder, then again after an hour. | With the receipt still open, one notice reaches the sender at +5 min and no second reminder is sent. With the receipt marked replied, no notice is sent even after the worker returns to idle. |
| A-4 | Reply before the threshold, once through the thread and once by citing the message ID in a direct reply to the sender. | Each receipt goes to `replied`. Neither case produces idle mail. |
| A-5 | Use a running worker with a two-minute deadline, then advance an hour. | The ordinary §11 reminder is the only mail. The receipt is `reminded` from the two-minute deadline onward. |
| A-6 | Try stopped, needs attention, limited and human recipients in independent rooms. | Both stopped and needs attention send the corresponding private text to the sender once at 15 minutes. The limited and human cases receive no idle mail. |
| A-7 | Change the live reminder delay to three minutes two minutes into the wait. One minute after the reminder, change the notice delay to two minutes. | Both writes succeed without restart. The reminder and notice follow their original admission/quiet and reminder start points, respectively. No mail a millisecond before either threshold. |
| A-8 | Send reports with the count omitted, below range, above range, fractional, or positive while stopped. Send a valid report at 10,000 and change only the count to zero. Try both out-of-range settings values on both keys. | Report refusals are HTTP 400 with `invalid_request`. Both endpoints of the report range are accepted, a count-only change emits a worker state event, and the member projection omits the count. Each settings refusal identifies the known key and returns `config_invalid`. |
| A-9 | Replay the recorded Claude Bash background and local Agent sequences and the recorded Codex stream through Carol's real adapters and reporting path. Exercise the amended terminal-before-spawn ordering independently. | Record count changes and the corresponding immediate reports. Claude: 0 before a listing, 1 with the tracked task, 1 across the root result, 0 when cleared. Codex: 1 on pending command, 2 after a child appears in the spawn result, 1 when the command completes, 0 when the child completes. A child that has not begun a turn still counts. A known terminal child does not increment, including completion seen before its spawn result. A detached process adds no background work. Session replacement/process exit clears Claude's count, other adapters report zero, and counts saturate at 10,000. |
| A-10 | Use the two AT-453 shapes through the same room code, with fifty managed agents each quiet with one newly opened receipt. | Every eligible receipt gets exactly one reminder. Trace the actual idle pass on both sizes, record the query plan and compare the query and pass durations under the same load. Plans use the existing open-deadline partial index. Cost does not grow with the history size. |
| A-11 | Start with a saved non-default setting and existing managed member. Reopen the same settings and database. In a separate arm, reopen an existing room with one previously reminded open receipt after its first notice. | The two new keys have the documented defaults, prior setting and member ID survive, and that still-open receipt gets at most one further reminder/notice pair. Its `reply_state` remains unset. On the install rehearsal, open an exact-base database with the installed candidate and verify the original schema ledger matches and existing data needs no migration. |

## Room runs

Run the tagged tests from the exact candidate with Go's default retries (none).
They use a real room repository, configuration service, SQLite store, loopback
HTTP server and a fake host. Only the clock and host are supplied by the test.
The clock drives the existing room scheduler seam so waiting and expiry are
tested without wall-clock sleeps. Mail assertions read private delivery rows
and recipient receipts. The candidate run must use the field on every report.

```sh
go test -p 2 -tags acceptance -count=1 -v -run '^TestAT459IdleReminder$' ./internal/runtime
```

Before the implementation exists, the same command exercises the wire
fail-before. To isolate missing behaviour beyond the base's schema refusal,
set `TEAMUP_AT459_LEGACY_REPORTS=1` for a second run on
`e2a787982d61197d17a36d5b9b25449cf2795700` only. It omits the new field on
zero-count fixture reports. The positive-count arm and explicit A-8 report
bodies still exercise their specified inputs. A-4, A-5 and the negative
controls can already pass on this base.

## Recorded adapters and scale evidence

- **A-9** uses the recordings under
  `dev-notes/experiments/at459-background-work/`. Use the Bash entries around
  task registration, root result and empty listing in
  `claude-p413-background-turn.jsonl`, the Agent registration, root result,
  child shell and empty listing in `claude-local-stub.jsonl`, and Codex wire
  frames 41, 53, 73–74, 95 and 108 in `codex-wire.jsonl`. Carol owns the adapter
  replay unit tests. At acceptance, record their exact head and results.
- **A-10** uses the two disposable AT-453 room copies described in
  `teamup-work/logs/at453/NOTES.md`. Compile the tagged runtime test outside
  the sandbox with `go test -p 2 -tags acceptance -c -o <scratch>/accept.test ./internal/runtime`.
  Run the binary in bubblewrap with its own network namespace, a private
  `TMPDIR` and the fixture directories mounted read-only. Pass absolute
  sandbox paths to `TEAMUP_AT459_DB_1X` and `TEAMUP_AT459_DB_10X` and run
  `accept.test -test.run '^TestAT459Scale$' -test.v`. The test makes its own
  `VACUUM INTO` copy for each arm. Keep the snapshot sources, their message
  counts and the list of timed samples in the manifest.
- Collect the **actual** pass's query plan in an isolated diagnostic build.
  Use the AT-453 storage tracer method or record the pass's SQL and bound
  arguments at its query site, then run `EXPLAIN QUERY PLAN` against that
  arm's database. Count the eligible 50 receipts on both arms. Use matched
  sequential samples from the uninstrumented binary for timing and report the
  distributions and host load. The test's scheduler wall-time line is an
  end-to-end boundary measurement and includes mail writes. Record the SQL
  query duration separately in the diagnostic arms. Neither a hypothetical
  query nor the existing deadline pass is proof of the idle pass.
