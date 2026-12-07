# Room configuration tests

Use the `acceptance` build tag and set `CONFIG_FIXTURE_BINARY` to the exact core build,
`CONFIG_FIXTURE_EXPECTED_SHA256` to its checksum, and `CONFIG_FIXTURE_SCRATCH` to a short scratch path.
The room starts via the core installer, independently of the launcher.

`TestStartsWithOnlySettingsFile` exercises a room with only
`.teamup/config/settings.json` present, then reads the settings through the CLI.
The rest of the cases use scratch rooms with scripted HTTP callers.
