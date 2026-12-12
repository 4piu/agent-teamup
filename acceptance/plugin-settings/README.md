# Plugin settings files acceptance

Real room, real `teamup` entry, real Web UI launcher, a disposable HOME and a
scratch project. No model, native app or credential; never the live room or
port 4179. Plugin bundles are assembled from the checkout under test (manifest,
notices, `schemas/`, `config-defaults/`, the built program) and installed with
`teamup install <bundle>`; the Web UI's page assets are committed, so no npm run.

Run: `go test -tags acceptance ./acceptance/plugin-settings -count=1 -v`
(`PS_SCRATCH` = scratch parent, `PS_KEEP=1` keeps folders).

| Test | Cases | Route |
|---|---|---|
| `TestInstallWritesPluginSettingsFiles` | install writes one short file per plugin | CLI install, read `.teamup/config/` |
| `TestPageSavesItsPortAndRoomLineShowsIt` | page saves its port; room line and status screen | `web start`, `web stop`, `stop`, `start`, bare `teamup` |
| `TestListenHostSetRunningAndStopped` | `config set` running and stopped; any-address bind | CLI; GET from the machine's non-loopback IPv4 |
| `TestSettingRefusalsLeaveTheFileAlone` | refusals, file unchanged | CLI, room running and stopped |
| `TestListenOverrideIsForOneRun` | `--listen` is for this run only | CLI |
| `TestConfigShowListsPluginSettings` | text and `--json` listing | CLI |
| `TestOldPluginFolderIsRefused` | `config/plugins/` refused visibly | CLI |
| `TestInstallRefusalsChangeNothing` | wrong schema key; shared short name | CLI install of a modified bundle |
| `TestRefusedPortWriteKeepsServing` | port write refused with 500 | real launcher on its bootstrap, real room behind a pass-through proxy that answers only the port `PUT` with 500 |
