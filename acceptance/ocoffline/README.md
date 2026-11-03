# OCOFFLINE integration cases

Frozen spec: dev-notes `300c2b6`,
`implementation/2026-11-03-ocoffline-opencode-signin-contract-claude.md`.

Run the `TestIntegrationOCOffline` cases in `acceptance/followup` with
`-tags 'acceptance p6one'`, an exact built `FU_BINARY` and its
`FU_EXPECTED_SHA256`, a short owned `FU_SCRATCH`, and `-count=1`.
These are opt-in real-app integration cases; A-2 makes one minimal real turn.

- A-1/B-1/B-2: start the same signed-in worker with its real OpenCode server
  inside `bwrap --unshare-net`. Observe Recovering, never Needs you, and the
  exact warning after the configured 5000 ms warning interval.
- A-2/B-3: restore network access for the next adapter launch without pressing
  Start. Require running/idle within 30 seconds, Seen for one normal addressed
  message and exactly one matching user record in the same native subject.
- A-3/B-1: a separate worker's disposable home starts with a private native
  SQLite backup, then has its copied credentials removed while stopped.
  Require Needs you and the exact sign-in reason for `opencode-go`.

The signed-in arm uses the owner's installed OpenCode and home from a fresh
scratch project. The no-credential arm changes only its own copy and removes
that home afterwards. Only newly created sessions are deleted. No existing
worker, owner session or live room is selected.

`native.py` relays actual native HTTP responses without changing them. The
network-isolated server is reached through a filesystem Unix socket relay;
the host stays connected to its scratch room. Catalog and active-credential
counts establish the fault precondition; credential values and headers are
never recorded. Removing the fault marker restores real network access for
the next automatic launch. The controller itself decides when to retry.

Keep the first failure, exact command, source head, full output, native fault
observations, worker transitions and cleanup record. A-3 is a control and may
already pass on the base. A-1 failure does not skip A-2's independent bound.
