# Real-room follow-up tests

Build the exact core under test and set `FU_BINARY` to its absolute path,
`FU_EXPECTED_SHA256` to its checksum, and `FU_SCRATCH` to a short, owned scratch
directory. The harness uses the given core directly with a disposable room.

To test the connector-protocol floor across the room routes:

```sh
go test -tags acceptance -count=1 -timeout 2m \
  -run '^TestMinimumProtocolOnEveryRoute$' -v ./acceptance/followup
```

The launcher compatibility case also requires a separately built Web UI
executable pinned to launcher protocol 2. Build it with the linker symbol in
`launcher_test.go`, then set `FU_WEBUI_BINARY` and `FU_WEBUI_EXPECTED_SHA256`.
Run `TestLauncherRefusesOlderRoomWithoutRetry` with the acceptance tag. The
recording proxy forwards the real launcher requests and room responses.

Run addressed-mail cases with a longer timeout. The 10,000-send backlog case
has its own invocation:

```sh
go test -tags 'acceptance addressedmail' -count=1 -timeout 45m \
  -run '^TestAddressedMail' -skip '^TestAddressedMailHoliday$' -v ./acceptance/followup
go test -tags 'acceptance addressedmail' -count=1 -timeout 10m \
  -run '^TestAddressedMailHoliday$' -v ./acceptance/followup
```

Cases that retain their copied database and SQL evidence use
`$FU_EVIDENCE_DIR/<test>`, defaulting to the scratch evidence folder.
