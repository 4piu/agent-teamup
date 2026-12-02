# AT-435 browser-above-unit acceptance cases

These cases exercise the committed `teamup` manager and `teamup-core` through
one private scratch project. They cover the integration-owned acceptance
surface from `dev-notes/implementation/at435-built-in-profiler.md`:

- **A-2:** save all six profile kinds from a real profiling-enabled server,
  read each with `go tool pprof -top`, and bound the two-second CPU recording.
- **A-3:** reject a concurrent CPU recording, then accept another recording
  after the first one finishes.
- **A-4:** disconnect a CPU client and immediately reuse the CPU-profile slot.
- **A-6:** enforce the default directory/file modes and refuse an existing
  explicit output file without changing it.
- **A-7:** keep the developer command out of ordinary help, configuration and
  diagnostics; expose its direct help page; record the exact startup suffix.
- **A-8:** prove the profiled server owns no listening TCP or UDP socket.

A-1 and A-5 are developer-owned unit cases. In particular, A-5 reads Go
runtime state and is intentionally not duplicated here.

Build both executables from the exact head and run with a disk-backed scratch
root (never `/tmp`):

```sh
go build -o "$RUN/bin/teamup" ./cmd/teamup
go build -o "$RUN/bin/teamup-core" ./cmd/teamup-core
AT435_ENTRY="$RUN/bin/teamup" \
AT435_CORE="$RUN/bin/teamup-core" \
AT435_SCRATCH="$RUN/cases" \
python3 acceptance/at435/run.py
```

The runner uses no retries. It scrubs inherited `TEAMUP_*` variables, records
each command and result in `results.json`, and stops the scratch server on
exit. Set `AT435_KEEP=1` only when retaining the scratch project for diagnosis.
