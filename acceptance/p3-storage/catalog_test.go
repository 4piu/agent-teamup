//go:build acceptance

package p3storage

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func fmtSprintf(format string, args ...any) string { return fmt.Sprintf(format, args...) }

type catalogRow struct {
	Case, Contract string
	Tests          []string // executable tests; empty means planned, not coded
	Note           string
}

// The complete Ready-requires list from contract A8 (17 cases). A row lists
// only tests that exist in this package.
var catalog = []catalogRow{
	{"A1", "C-1", []string{"TestA1FiveFolderLayout"}, ""},
	{"A3", "C-1", []string{"TestA3HostRecordsLiveInData"}, "real session manager with the default init config (A10 H1)"},
	{"A7", "A6-4", []string{"TestA7WrongSchemaRefused", "TestA7HostStoreWrongSchemaRefused"}, "host half: plugin status shows start_failure or last_failure, room up, SHA kept, the manager's stderr log under logs/plugins names the mismatch (H2)"},
	{"B1", "C-12", []string{"TestB1BackupAndRestore", "TestB1MissingAttachmentIsNeverSilent"}, "manifest per A10 M1"},
	{"B2", "C-2 C-12", []string{"TestB2BackupUnderTraffic"}, "manifest per A10 M1"},
	{"B4", "C-3", []string{"TestB4FailedBackupLeavesNothing", "TestB4SecondBackupWhileOneRuns"}, "TestB4SecondBackupWhileOneRuns is the real-overlap check (S1)"},
	{"C1", "C-5", []string{"TestC1NewestConnectionWins"}, ""},
	{"C2", "C-13", []string{"TestC2ReplacedClientStaysDown"}, "real connector processes; stderr (L1); operator-stream and stderr no-attempt evidence"},
	{"C5", "C-8", []string{"TestC5RemovedMemberRefused"}, ""},
	{"C7", "C-4", []string{"TestC7OldConnectorRefused", "TestC7OldConnectorToolResultAndLog"}, "TestC7OldConnectorToolResultAndLog uses the real base connector (T1)"},
	{"D1", "C-6 C-10", []string{"TestD1DropAndReplay"}, ""},
	{"D2", "C-7", []string{"TestD2RoomRestart"}, "two scripted clients plus the real Claude connector"},
	{"D3", "C-10", []string{"TestD3CursorEdges"}, "atomic W+1 check for missing, beyond-W and below-floor (floor raised by create, post, delete of a channel, F1); live.snapshot id W with cursor_reset and cursor (F2)"},
	{"D4", "A6-4 D7", []string{"TestD4ReconnectBackoff"}, "real connector, listener on the room socket path"},
	{"E2", "C-6", []string{"TestE2SilentLoss"}, ""},
	{"E4", "D8", []string{"TestE4PresenceAndStatusSeparate"}, ""},
	{"F1", "C-9", []string{"TestF1EventsNeverWake"}, "stand-in counts mailbox.wake frames"},
}

func TestCatalogCoversEverySeventeenCasesOnce(t *testing.T) {
	want := strings.Fields("A1 A3 A7 B1 B2 B4 C1 C2 C5 C7 D1 D2 D3 D4 E2 E4 F1")
	if len(catalog) != len(want) {
		t.Fatalf("catalog has %d rows, want %d", len(catalog), len(want))
	}
	for i, id := range want {
		if catalog[i].Case != id {
			t.Fatalf("row %d is %s, want %s", i, catalog[i].Case, id)
		}
		if len(catalog[i].Tests) == 0 {
			t.Fatalf("row %s lists no executable test", id)
		}
	}
}

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

// The backoff oracle is pure and checked against known-good and known-bad
// series before it is trusted on a real run.
func TestBackoffOracleTable(t *testing.T) {
	good := [][]time.Duration{
		{ms(500), ms(1000), ms(2000), ms(4000), ms(8000), ms(10000), ms(10000), ms(10000)},
		{ms(250), ms(500), ms(1000), ms(2000), ms(4000), ms(8000), ms(10000), ms(10000)},
	}
	bad := map[string][]time.Duration{
		"tight loop":       {ms(50), ms(50), ms(50), ms(50), ms(50), ms(50), ms(50), ms(50)},
		"never doubles":    {ms(500), ms(500), ms(500), ms(500), ms(500), ms(500), ms(500), ms(500)},
		"never caps":       {ms(500), ms(1000), ms(2000), ms(4000), ms(8000), ms(8100), ms(8200), ms(8300)},
		"exceeds cap":      {ms(500), ms(1000), ms(2000), ms(4000), ms(8000), ms(16000), ms(16000), ms(16000)},
		"drops after cap":  {ms(500), ms(1000), ms(2000), ms(4000), ms(8000), ms(10000), ms(1000), ms(10000)},
		"slow first retry": {ms(3000), ms(6000), ms(10000), ms(10000), ms(10000), ms(10000), ms(10000), ms(10000)},
	}
	for i, series := range good {
		if reason := backoffViolation(series); reason != "" {
			t.Errorf("good series %d rejected: %s", i, reason)
		}
	}
	for name, series := range bad {
		if backoffViolation(series) == "" {
			t.Errorf("bad series %q accepted", name)
		}
	}
}
