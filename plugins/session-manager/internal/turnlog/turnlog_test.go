package turnlog

import (
	"testing"
	"time"
)

// The terminal values below are the ones observed from each installed
// harness in recorded sessions. A value never observed is
// Unmapped and keeps its raw text.
func TestDispositionMappingFollowsTheNativeTerminalTable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		got    Disposition
		native string
		want   Disposition
		raw    string
	}{
		{"codex completed", d(FromCodex("completed", "")), "", Completed, "completed"},
		{"codex failed keeps its error kind", d(FromCodex("failed", "usageLimitExceeded")), "", Failed, "failed/usageLimitExceeded"},
		{"codex interrupted", d(FromCodex("interrupted", "")), "", Cancelled, "interrupted"},
		{"codex still in progress is unmapped", d(FromCodex("inProgress", "")), "", Unmapped, "inProgress"},
		{"claude success", d(FromClaude("success", "completed", false, "completed")), "", Completed, "success/completed/completed"},
		{"claude aborted tools", d(FromClaude("error_during_execution", "aborted_tools", true, "cancelled")), "", Cancelled, "error_during_execution/aborted_tools/cancelled"},
		{"claude aborted streaming", d(FromClaude("error_during_execution", "aborted_streaming", true, "cancelled")), "", Cancelled, "error_during_execution/aborted_streaming/cancelled"},
		{"claude api error is failed", d(FromClaude("success", "api_error", true, "cancelled")), "", Failed, "success/api_error/cancelled"},
		{"claude unseen subtype is unmapped", d(FromClaude("error_max_turns", "max_turns", false, "completed")), "", Unmapped, "error_max_turns/max_turns/completed"},
		{"copilot end_turn", d(FromACP("end_turn", false, false)), "", Completed, "end_turn"},
		{"copilot end_turn after a Teamup cancel", d(FromACP("end_turn", true, false)), "", Cancelled, "end_turn"},
		{"copilot end_turn after the deadline cancel", d(FromACP("end_turn", true, true)), "", TimedOut, "end_turn"},
		{"copilot cancelled", d(FromACP("cancelled", false, false)), "", Cancelled, "cancelled"},
		{"copilot max_tokens is unmapped", d(FromACP("max_tokens", false, false)), "", Unmapped, "max_tokens"},
		{"copilot max_turn_requests is unmapped", d(FromACP("max_turn_requests", false, false)), "", Unmapped, "max_turn_requests"},
		{"copilot refusal is unmapped", d(FromACP("refusal", false, false)), "", Unmapped, "refusal"},
		{"opencode succeeded", d(FromOpenCode("succeeded")), "", Completed, "succeeded"},
		{"opencode failed", d(FromOpenCode("failed")), "", Failed, "failed"},
		{"opencode interrupted", d(FromOpenCode("interrupted")), "", Cancelled, "interrupted"},
		{"opencode other", d(FromOpenCode("length")), "", Unmapped, "length"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Fatalf("disposition = %q, want %q", tc.got, tc.want)
			}
		})
	}
	// The raw native value is returned unchanged as the second result.
	if _, raw := FromACP("refusal", false, false); raw != "refusal" {
		t.Fatalf("raw = %q", raw)
	}
	if _, raw := FromClaude("error_during_execution", "aborted_tools", true, "cancelled"); raw != "error_during_execution/aborted_tools/cancelled" {
		t.Fatalf("raw = %q", raw)
	}
}

func d(disposition Disposition, _ string) Disposition { return disposition }

func TestAdjustForControlsOnlyChangesACompletedEndTurn(t *testing.T) {
	at := time.Now()
	cancel := []ControlEvent{{Kind: ControlCancel, At: at, Result: "requested"}}
	deadline := []ControlEvent{{Kind: ControlDeadlineCancel, At: at, Result: "requested"}}
	if got := AdjustForControls(Terminal{Disposition: Completed, NativeTerminal: "end_turn"}, cancel); got.Disposition != Cancelled {
		t.Fatalf("cancel: %+v", got)
	}
	if got := AdjustForControls(Terminal{Disposition: Completed, NativeTerminal: "end_turn"}, deadline); got.Disposition != TimedOut {
		t.Fatalf("deadline: %+v", got)
	}
	for _, unchanged := range []Terminal{
		{Disposition: Completed, NativeTerminal: "completed"},
		{Disposition: Failed, NativeTerminal: "end_turn"},
		{Disposition: Unmapped, NativeTerminal: "refusal"},
	} {
		if got := AdjustForControls(unchanged, cancel); got != unchanged {
			t.Fatalf("%+v became %+v", unchanged, got)
		}
	}
	if got := AdjustForControls(Terminal{Disposition: Completed, NativeTerminal: "end_turn"}, []ControlEvent{{Kind: ControlStopTask}}); got.Disposition != Completed {
		t.Fatalf("a stop task is not a cancel: %+v", got)
	}
}

func TestDigestNeverReturnsTheText(t *testing.T) {
	sum, size := Digest("secret prompt")
	if size != 13 || len(sum) != 64 {
		t.Fatalf("%q %d", sum, size)
	}
}

func TestSafeRecorderRecordsNothing(t *testing.T) {
	recorder := Safe(nil)
	if id, err := recorder.Submit(nil, Submission{}); id != "" || err != nil {
		t.Fatal(id, err)
	}
}
