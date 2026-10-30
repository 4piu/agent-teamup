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
	{"C7", "C-4", []string{"TestC7OldConnectorRefused", "TestC7UpgradedRoomRefusesRunningConnector"}, "room refusal on both routes; real upgrade path: running protocol-1 connector, supported stop, install --from with BuildProtocol=2 via GOFLAGS, restart, sentence in tool result and stderr (A11)"},
	{"D1", "C-6 C-10", []string{"TestD1DropAndReplay"}, ""},
	{"D2", "C-7", []string{"TestD2RoomRestart"}, "two scripted clients plus the real Claude connector"},
	{"D3", "C-10", []string{"TestD3CursorEdges"}, "atomic W+1 check for missing, beyond-W and below-floor (floor raised by create, post, delete of a channel, F1); live.snapshot id W with cursor_reset and cursor (F2)"},
	{"D4", "A6-4 D7", []string{"TestD4ReconnectBackoff"}, "real connector, listener on the room socket path; two dials per attempt grouped by the source-backed count, gaps 250 doubling to 10 s +-10%"},
	{"E2", "C-6", []string{"TestE2SilentLoss"}, ""},
	{"E4", "D8", []string{"TestE4PresenceAndStatusSeparate"}, ""},
	{"F1", "C-9", []string{"TestF1EventsNeverWake"}, "stand-in counts messages at the real Claude connector's native intake"},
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

// The backoff oracle and the dial grouping are pure and checked against known
// good and bad series before they are trusted on a real run.
func TestBackoffOracleTable(t *testing.T) {
	good := []time.Duration{ms(250), ms(500), ms(1000), ms(2000), ms(4000), ms(8000), ms(10000), ms(10000), ms(10000)}
	if reason := backoffViolation(good); reason != "" {
		t.Errorf("good series rejected: %s", reason)
	}
	bad := map[string][]time.Duration{
		"constant 250":      {ms(250), ms(250), ms(250)},
		"tight loop":        {ms(50), ms(100)},
		"first too slow":    {ms(500), ms(1000)},
		"no doubling":       {ms(250), ms(500), ms(500)},
		"never reaches cap": {ms(250), ms(500), ms(1000), ms(2000), ms(4000), ms(8000), ms(8000)},
		"above cap":         {ms(250), ms(500), ms(1000), ms(2000), ms(4000), ms(8000), ms(16000)},
		"drops after cap":   {ms(250), ms(500), ms(1000), ms(2000), ms(4000), ms(8000), ms(10000), ms(1000)},
	}
	for name, series := range bad {
		if backoffViolation(series) == "" {
			t.Errorf("bad series %q accepted", name)
		}
	}
}

func TestAttemptGroupingTable(t *testing.T) {
	base := time.Unix(100, 0)
	at := func(ms int) time.Time { return base.Add(time.Duration(ms) * time.Millisecond) }
	// complete pairs at 0, 250, 750 before the cutoff: gaps 250 and 500
	got, note, err := groupAttempts([]time.Time{at(0), at(1), at(250), at(251), at(750), at(751)}, at(1000))
	if err != nil || note != "" || len(got) != 3 || got[1].Sub(got[0]) != 250*time.Millisecond || got[2].Sub(got[1]) != 500*time.Millisecond {
		t.Errorf("pairs not grouped: %v %q %v", got, note, err)
	}
	// a pair that straddles the cutoff and completes in the grace second is counted and reported
	if got, note, err := groupAttempts([]time.Time{at(0), at(1), at(250), at(251)}, at(250)); err != nil || note == "" || len(got) != 2 {
		t.Errorf("straddling pair: %v %q %v", got, note, err)
	}
	// a group that starts after the cutoff is not observed
	if got, _, err := groupAttempts([]time.Time{at(0), at(1), at(600), at(601)}, at(500)); err != nil || len(got) != 1 {
		t.Errorf("group after the cutoff: %v %v", got, err)
	}
	// a slow last pair is malformed even next to the cutoff
	if _, _, err := groupAttempts([]time.Time{at(0), at(1), at(250), at(400)}, at(500)); err == nil {
		t.Error("a slow last pair was accepted")
	}
	// a lone dial before the cutoff stays alone after the grace second: malformed
	if _, _, err := groupAttempts([]time.Time{at(0), at(1), at(250)}, at(500)); err == nil {
		t.Error("a lone dial before the cutoff was accepted")
	}
	if _, _, err := groupAttempts([]time.Time{at(0), at(1), at(250), at(400), at(750), at(751)}, at(1000)); err == nil {
		t.Error("a slow pair in the middle was accepted")
	}
	if _, _, err := groupAttempts([]time.Time{at(0), at(1), at(2), at(250), at(251), at(252)}, at(1000)); err == nil {
		t.Error("a group of three dials was accepted")
	}
	if _, _, err := groupAttempts([]time.Time{at(0), at(250), at(251)}, at(1000)); err == nil {
		t.Error("a lone dial followed by a pair was accepted")
	}
}
