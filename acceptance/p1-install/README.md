# P1 install acceptance (tester-owned)

Drives the compiled `teamup` entry against a disposable HOME and clean scratch
checkouts. No native app, model call or credential; never the live room.
Run: `go test -tags acceptance ./acceptance/p1-install -run 'TestC1FirstInstallFromSource'`
(`P1_SCRATCH` = scratch parent, `P1_KEEP=1` keeps folders).

Cases: C-1..C-9, C-11..C-15 of the frozen P1 contract (`TestC<n>...`). C-10 and
the combined X cases are release acceptance (P8), not here.

C-11 (b), (c) use a filesystem fault at the stage after plugin publication
(`.teamup/bin` read-only, then `.teamup` read-only) instead of a product fault
flag. Where the fault lands depends on the developer's staging layout; see the
return packet.

## Retired `scripts/install_test.go` (TestLocalProjectInstallAndUpdate)

| Old case | New property (`prebuilt_install_test.go`, `TestPrebuiltInstallProperties`) |
|---|---|
| wrong `--expected-sha256` refused; no target left | "wrong digest is refused and leaves no core" (`teamup install <core> --sha256`) |
| install selects the core; `VerifyCore`; source "local", version 1.2.3 | "install selects a core that runs": pinned core answers `version --json` 1.2.3 and `plugin list`. The record's own fields are C-13 (`source.kind=file`). |
| project path with a space | the sandbox project folder is `project with space` |
| `--project .` and default project from cwd | install runs in the project folder; "a relative source path installs" |
| explicit empty `--project` refused (`usage:`) | no `--project` flag exists; replaced by "install outside a project is refused" |
| interrupted update recovered (backup + recovery record) | "interrupted update is recovered by the next install" (same record and backup layout) |
| core update keeps plugin selection | "a core update keeps the plugin selection" with the real session-manager bundle |
| symbolic-link source refused | "a symbolic-link source is refused" |
| symbolic-link target refused, left alone | "a symbolic-link target is refused and left alone" |
