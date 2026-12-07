# Room storage and connection tests

Use the `acceptance` build tag and set `STORAGE_FIXTURE_BINARY` to the exact core build,
`STORAGE_FIXTURE_EXPECTED_SHA256` to its checksum, and `STORAGE_FIXTURE_SCRATCH` to a short scratch path.
The harness runs the binary directly with disposable home and XDG directories,
and contacts the real room through its Unix socket.

Set `STORAGE_FIXTURE_CANDIDATE_CHECKOUT` to the clean checkout to test an upgrade against a
running connector. That case installs a core whose Go linker flags override the
connector protocol, then verifies the previously running connector is refused.
