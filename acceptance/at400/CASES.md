AT-400 tester cases from the spec frozen in dev-notes c37cf21. Product
control is aa8d75c2d837b4135b1f0b58b2f179c2d321e9f8.

- A-1 exercises both halves of opt-in separately, using a pre-existing browser
  preference for the missing-address arm. Each arm throws once and types
  100 keys. Both must leave the SDK inactive and send zero requests.
- A-2 traces uncaught, console, and long-frame reports from the browser POST
  through the launcher to an isolated HTTPS ingest. It checks the exception
  metadata, the long frame, the destination, the synthetic auth key, and the
  unchanged envelope.
- A-3 puts a synthetic name on a person and channel, sends a message with a
  synthetic file, and delivers error, console, rejection and slow-frame data.
  The thrown error puts the canary in a short and a long quoted part. Both
  are replaced with an ellipsis, and every forwarded body must omit the
  canary and actual fixture IDs (spec amendment 0a26c20).
- A-5 turns reporting on, off during a burst, and on again in the same
  document. An identical sequence of one marked error and one forced long
  frame yields one report of each while on and zero while off. The case
  also checks silent drop without retry on an upstream refusal and verifies
  that clearing the address stops the open page (spec amendment 2651bbb).
- GET /v1/config conformance checks the blank default, label/group and live
  write/clear round trips over the real room API.
- A-6 compares the page response CSP header byte for byte with the saved
  control header. Run the candidate with `--csp-baseline` pointing at one of
  the control run's `cases/at400-*/csp.txt` files. Timing follows Wanda's
  AT-399 reference input-to-next-paint method (100 keys, 100 moves per divider).
  Repeat the same measurement after switching off in the same loaded page,
  apply AT-399's bounds in both states, and retain both sample sets.
- The Settings case exercises General and Room at 1440 and 390 and runs the
  shared bounds and axe checks. A-4 is Gary's unit coverage. A-7 is owner smoke.

Run from this tester checkout with the control or composed product hash:

```sh
go test -count=1 -p=2 ./conformance -run '^TestAT400ErrorReportsConfig$' -v
python3 acceptance/at400/run.py --head aa8d75c2d837b4135b1f0b58b2f179c2d321e9f8 --scratch /var/tmp/at400-ctrl --evidence /home/foo/Documents/Project/teamup-work/logs/at400/tess/control --node-modules /home/foo/Documents/Project/agent-teamup/plugins/webui/node_modules
```

The runner archives that product hash, stages only the dedicated browser
cases, and builds the launcher with committed shipping assets. The browser,
room and ingest share a disposable container with loopback-only networking.
The DSN key is synthetic. TLS trust comes from a short-lived local fixture.

Before starting a browser run, check that no timing run holds the heavy lock
and that starting this run keeps the machine at two browser runs or fewer.
This scratch runner checks load, available memory and disk before the build
and again before launch. The A-6 timing run requires its own lock.
The browser cap is 6 GiB. The manifest logs machine memory available at
launch and the container cgroup's peak in bytes and memory event counters.
