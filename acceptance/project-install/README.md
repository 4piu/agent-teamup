# Project install acceptance

Drives the compiled `teamup` entry against a disposable HOME and clean scratch
checkouts. No native app, model call or credential; never the live room.
Run: `go test -tags acceptance ./acceptance/project-install -run 'TestFirstInstallFromSource'`
(`INSTALL_FIXTURE_SCRATCH` = scratch parent, `INSTALL_FIXTURE_KEEP=1` keeps folders).

The cases cover install, update and recovery. Release packaging has separate acceptance.

The interrupted-install cases inject faults with `TEAMUP_TEST_FAIL_AT` and
`TEAMUP_ENABLE_TEST_COMMANDS`. They also check read-only
`.teamup/programs/core` and `.teamup` directories.

## Retired `scripts/install_test.go` (TestLocalProjectInstallAndUpdate)

| Old case | New property (`prebuilt_install_test.go`, `TestPrebuiltInstallProperties`) |
|---|---|
| wrong `--expected-sha256` refused; no target left | "wrong digest is refused and leaves no core" (`teamup install <core> --sha256`) |
| install selects the core; `VerifyCore`; source "local", version 1.2.3 | "install selects a core that runs": pinned core answers `version --json` 1.2.3 and `plugin list`. The install record identifies the file source (`source.kind=file`). |
| project path with a space | the sandbox project folder is `project with space` |
| `--project .` and default project from cwd | install runs in the project folder; "a relative source path installs" |
| explicit empty `--project` refused (`usage:`) | no `--project` flag exists; replaced by "install outside a project is refused" |
| interrupted update recovered (backup + recovery record) | "interrupted update is recovered by the next install" (same record and backup layout) |
| core update keeps plugin selection | "a core update keeps the plugin selection" with the real session-manager bundle |
| symbolic-link source refused | "a symbolic-link source is refused" |
| symbolic-link target refused, left alone | "a symbolic-link target is refused and left alone" |
