//go:build acceptance

package p3storage

import (
	"fmt"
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
// package-local tests or explicitly qualified surviving follow-up cases.
var catalog = []catalogRow{
	{"A1", "C-1", []string{"TestA1FiveFolderLayout"}, ""},
	{"A3", "C-1", []string{"followup.TestFUC7aHostRecordsLiveInData"}, "real session manager with the default init config (A10 H1)"},
	{"A7", "A6-4", []string{"TestA7WrongSchemaRefused", "followup.TestFUC7dHostStoreWrongSchemaRefused"}, "host half: plugin status shows start_failure or last_failure, room up, SHA kept, the manager's stderr log under logs/plugins names the mismatch (H2)"},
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
	{"D4", "A6-4 D7", []string{"TestD4ReconnectBackoff"}, "real connector, listener on the room socket path; retry bursts independent of request count; gaps 1 s doubling to 30 s +-10%"},
	{"E2", "C-6", []string{"TestE2SilentLoss"}, ""},
	{"E4", "D8", []string{"TestE4PresenceAndStatusSeparate"}, ""},
	{"F1", "C-9", []string{"TestF1EventsNeverWake"}, "stand-in counts messages at the real Claude connector's native intake"},
}

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

// The backoff oracle and the dial grouping are pure and checked against known
// good and bad series before they are trusted on a real run.
func TestBackoffOracleTable(t *testing.T) {
	good := []time.Duration{ms(1000), ms(2000), ms(4000), ms(8000), ms(16000), ms(30000), ms(30000)}
	if reason := backoffViolation(good); reason != "" {
		t.Errorf("good series rejected: %s", reason)
	}
	bad := map[string][]time.Duration{
		"tight loop":        {ms(50), ms(100)},
		"old policy":        {ms(250), ms(500)},
		"first too slow":    {ms(2000), ms(4000)},
		"no doubling":       {ms(1000), ms(2000), ms(2000)},
		"never reaches cap": {ms(1000), ms(2000), ms(4000), ms(8000), ms(16000), ms(16000)},
		"above cap":         {ms(1000), ms(2000), ms(4000), ms(8000), ms(16000), ms(60000)},
		"drops after cap":   {ms(1000), ms(2000), ms(4000), ms(8000), ms(16000), ms(30000), ms(1000)},
	}
	for name, series := range bad {
		if backoffViolation(series) == "" {
			t.Errorf("bad series %q accepted", name)
		}
	}
}

func TestAttemptGroupingTable(t *testing.T) {
	base := time.Unix(100, 0)
	at := func(n int) time.Time { return base.Add(ms(n)) }
	// Each retry can make one or many requests. Only its observed start matters.
	for _, stamps := range [][]time.Time{
		{at(0), at(1000), at(3000)},
		{at(0), at(1), at(2), at(1000), at(1001), at(3000), at(3001), at(3002), at(3003)},
	} {
		got, _, err := groupAttempts(stamps, at(4000))
		if err != nil || len(got) != 3 || got[1].Sub(got[0]) != time.Second || got[2].Sub(got[1]) != 2*time.Second {
			t.Errorf("retry burst starts: %v %v", got, err)
		}
	}
	got, _, err := groupAttempts([]time.Time{at(0), at(1), at(1000)}, at(500))
	if err != nil || len(got) != 1 {
		t.Errorf("ignore attempts after cutoff: %v %v", got, err)
	}
	if _, _, err := groupAttempts([]time.Time{at(1000), at(0)}, at(2000)); err == nil {
		t.Error("out-of-order observation accepted")
	}
}
