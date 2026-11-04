# SCALEDISK acceptance (tester-owned)

Cases for spec SCALEDISK (dev-notes `fde20ec`, `implementation/2026-11-04-scaledisk-files-bounds-contract-claude.md`
and `interfaces/scaledisk.yaml`). Names, texts, codes and numbers come only from
that spec. Each case uses a fresh folder under `teamup-work/scratch/SCALEDISK`,
a disposable HOME and XDG set, the exact core build named by `SD_BINARY` /
`SD_EXPECTED_SHA256`, and scripted clients over the room's unix socket. No
model, native app, credential or live room.

```sh
S=/home/foo/Documents/Project/teamup-work/scratch/SCALEDISK
go build -o $S/build/teamup-core ./cmd/teamup-core
SD_BINARY=$S/build/teamup-core SD_EXPECTED_SHA256=$(sha256sum $S/build/teamup-core | cut -d' ' -f1) SD_SCRATCH=$S \
  go test -tags acceptance -count=1 -timeout 120m -v ./acceptance/scaledisk
```

Defaults are the spec's scale (A-1: 30 connectors and 2 plugins at 60 MiB; A-9/A-10:
2,000 attachments of 1 MiB; A-16: 5-minute wait). Smaller scales for a fast run are
`SD_MEMBERS`, `SD_MB`, `SD_ATT`, `SD_ATT_KB`, `SD_A2_LINES`, `SD_A3B_CYCLES`,
`SD_A16_WAIT_S`, `SD_A21_PROCS`; every run logs the scale it used (`SCALE ...`).
A verdict run uses no override.

## Drivers (tester-owned, real writers)

- `logdriver`: a connector stand-in. It calls the real `localroom.Room.LogDiagnostic`
  (the writer R-1 to R-9 name), attached (joined to the room, so a member ID) or
  unattached (no member). Every line is `<label> <8-digit sequence> xxx...`.
- `logplugin`: a plugin service installed through the normal plugin install. On
  commands from the test it writes lines, an unbroken byte run or a panic to its
  stderr, which the host logs to `logs/plugins/<plugin_id>.stderr.log`.

## Case map

| Case | Test | Notes |
|---|---|---|
| A-1 | `TestA1WeekAt30Agents` | connectors and two plugins; the room's `server.log` is A-3b |
| A-2 | `TestA2TwoProcessesOneMember` | |
| A-3 | `TestA3PanicTraceSurvivesRotation`, `TestA3bRoomLogDumpAfterRotation` | |
| A-4 | `TestA4LoweredLimitsApplyAtNextWrite` | the file that was current at the change was written under the old limit and may exceed 1 MiB; the new current file may not |
| A-5 to A-8 | `TestA5` to `TestA8` | A-7 pre-fills `server.log` by hand (nothing can drive the room's log) |
| A-9, A-10 | `TestA9TenBackupsRoomRunning`, `TestA10TenBackupsRoomStopped` | |
| A-11 to A-15 | `TestA11` to `TestA15` | |
| A-23 | `TestA23UnreadableDefaultFolder`, `TestA23bUnreadableManifestFolderIsSkipped` | `--to` with the default folder at mode 0000, room running and stopped; second arm: a newer folder with a mode-0000 manifest is skipped |
| A-16, A-17 | `TestA16AttachmentNoticeCLI`, `TestA17RaisedThresholdHidesNotice` and `plugins/webui/browser-tests/scaledisk-notice.real.spec.ts` | the page half needs `npm ci` and the W6 real-room environment |
| A-18 | `TestA18StorageRoute` | |
| A-19 | `TestA19SupersededBuildsRemoved` | uses plugin-only `install --from <clone> --plugin session-manager` (the Web UI plugin needs `npm ci`); an install that includes the core is refused while the room runs |
| A-20 | `TestA20DestroyRecognisesRotatedLogs` | oracle: no `Kept unrecognized entries` line |
| A-21 | `TestA21UnattachedProcessesShareOneLog` | |
| A-22 | `TestA22DismissRemovesMemberLogs` | BYOC member only; the worker Remove arm needs a managed-worker fixture and is not covered here |

## Not covered, and why

- The room's own `server.log` has no bulk writer, so A-1's "room 60 MiB" cannot be
  driven; the room log's rotation is covered by A-3b (SIGQUIT cycles at the 64 KiB
  minimum), A-5/A-7 and the shared-writer cases. A request to the design PM is in the
  return packet.
- A-22's worker arm (Remove on a managed worker).
- A-19's Web UI plugin.
