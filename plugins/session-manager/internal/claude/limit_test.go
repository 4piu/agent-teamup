package claude

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The 2026-10-28 five-hour record, verbatim (F-LIMIT section 1).
func fiveHourRecord(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "limit-five-hour-record.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

func writeTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTranscriptLimitReadsRecordedFiveHourRecord(t *testing.T) {
	path := writeTranscript(t, `{"type":"user","timestamp":"2026-10-28T11:05:38.377Z"}`, fiveHourRecord(t))
	found, reset := transcriptLimit(path, time.Date(2026, 10, 28, 11, 5, 0, 0, time.UTC))
	if !found || !reset.Equal(time.Unix(1793188800, 0)) {
		t.Fatalf("found=%v reset=%v", found, reset)
	}
}

func TestTranscriptLimitFallsBackToQuotaLimitsThenZero(t *testing.T) {
	record := fiveHourRecord(t)
	noParams := strings.Replace(record, `"apiErrorParams":{"rate_limit_info":{"status":"rejected","resetsAt":1793188800,`, `"apiErrorParams":{"rate_limit_info":{"status":"rejected",`, 1)
	if noParams == record {
		t.Fatal("test edit did not apply")
	}
	found, reset := transcriptLimit(writeTranscript(t, noParams), time.Time{})
	if !found || !reset.Equal(time.Unix(1793188800, 0)) {
		t.Fatalf("quotaLimits fallback: found=%v reset=%v", found, reset)
	}
	none := strings.Replace(noParams, `"quotaLimits":{"status":"rejected","resetsAt":1793188800,`, `"quotaLimits":{"status":"rejected",`, 1)
	found, reset = transcriptLimit(writeTranscript(t, none), time.Time{})
	if !found || !reset.IsZero() {
		t.Fatalf("no reset: found=%v reset=%v", found, reset)
	}
}

func TestTranscriptLimitIgnoresEarlierTurnsAndOtherRecords(t *testing.T) {
	path := writeTranscript(t, fiveHourRecord(t), `{"type":"assistant","timestamp":"2026-10-28T13:00:00.000Z","message":{"content":[]}}`)
	if found, _ := transcriptLimit(path, time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)); found {
		t.Fatal("an earlier turn's limit record was taken for this turn")
	}
	if found, _ := transcriptLimit(filepath.Join(t.TempDir(), "missing.jsonl"), time.Time{}); found {
		t.Fatal("a missing transcript reported a limit")
	}
}

// F-STOP rate_limit_event, verbatim.
const rateLimitEvent = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1793922000,"rateLimitType":"five_hour","overageStatus":"rejected","overageDisabledReason":"out_of_credits","isUsingOverage":false,"unifiedWindows":{"five_hour":{"utilization":0.06,"resetsAt":1793922000},"seven_day":{"utilization":0.17,"resetsAt":1794398400}}},"uuid":"52b7e45a-a5ad-4628-9cd1-a39d9533635f","session_id":"6a6a6978-3311-4c17-8972-05a17a43a64a"}`

func TestUsageWindowsFromRecordedEvent(t *testing.T) {
	var event streamEnvelope
	if err := json.Unmarshal([]byte(rateLimitEvent), &event); err != nil {
		t.Fatal(err)
	}
	got := usageWindows(event.RateLimitInfo)
	if len(got) != 2 || got[0].Slot != "five_hour" || got[0].WindowMinutes != 300 || math.Abs(got[0].UsedPercent-6) > 1e-9 || !got[0].ResetsAt.Equal(time.Unix(1793922000, 0)) ||
		got[1].Slot != "seven_day" || got[1].WindowMinutes != 10080 || math.Abs(got[1].UsedPercent-17) > 1e-9 || !got[1].ResetsAt.Equal(time.Unix(1794398400, 0)) {
		t.Fatalf("windows = %+v", got)
	}
	if empty := usageWindows([]byte(`{"status":"allowed"}`)); empty == nil || len(empty) != 0 {
		t.Fatalf("a frame without windows = %#v, want an empty set", empty)
	}
}

func TestTurnTraceDropsOldestBeyondBound(t *testing.T) {
	var trace turnTrace
	frame := []byte(`{"type":"x","pad":"` + strings.Repeat("a", 100<<10) + `"}`)
	for i := 0; i < 4; i++ {
		trace.add(frame)
	}
	got := trace.take()
	total := 0
	for _, f := range got {
		total += len(f)
	}
	if len(got) != 2 || total > maximumTurnTrace {
		t.Fatalf("kept %d frames, %d bytes", len(got), total)
	}
	if again := trace.take(); len(again) != 0 {
		t.Fatal("take did not reset")
	}
}

func TestReadLoopReportsLimitedInsteadOfIdle(t *testing.T) {
	const id = "6a6a6978-3311-4c17-8972-05a17a43a64a"
	init := `{"type":"system","subtype":"init","session_id":"` + id + `"}`
	result := `{"type":"result","subtype":"success","is_error":false,"terminal_reason":"completed","session_id":"` + id + `"}`
	path := writeTranscript(t, fiveHourRecord(t))
	run := func(transcript string) (kinds []string, limited []LimitedTurn, windows [][]UsageWindow) {
		c := runtimeController()
		c.managed = true
		c.turn.since = time.Date(2026, 10, 28, 11, 0, 0, 0, time.UTC)
		c.observe = func(kind string, _ error) { kinds = append(kinds, kind) }
		c.limited = func(l LimitedTurn) { limited = append(limited, l) }
		c.usage = func(w []UsageWindow) { windows = append(windows, w) }
		c.transcript = func(string) string { return transcript }
		c.readLoop(strings.NewReader(strings.Join([]string{init, rateLimitEvent, result, ""}, "\n")))
		return
	}
	kinds, limited, windows := run(path)
	if len(limited) != 1 || !limited[0].ResetAt.Equal(time.Unix(1793188800, 0)) || len(limited[0].Frames) != 3 {
		t.Fatalf("limited = %+v", limited)
	}
	for _, kind := range kinds {
		if kind == "idle" || kind == "error" {
			t.Fatalf("a limited turn also reported %q", kind)
		}
	}
	if len(windows) != 1 || len(windows[0]) != 2 {
		t.Fatalf("windows = %+v", windows)
	}
	// A free turn: no limit record, so the turn ends idle and nothing is limited.
	kinds, limited, _ = run(writeTranscript(t, `{"type":"user","timestamp":"2026-10-28T11:05:38.377Z"}`))
	if len(limited) != 0 || len(kinds) == 0 || kinds[0] != "idle" {
		t.Fatalf("free turn: kinds=%v limited=%+v", kinds, limited)
	}
}

func TestStreamRateLimitFrameIsLimitedWithoutTranscript(t *testing.T) {
	const id = "6a6a6978-3311-4c17-8972-05a17a43a64a"
	var limited []LimitedTurn
	c := runtimeController()
	c.managed = true
	c.turn.since = time.Now()
	c.limited = func(l LimitedTurn) { limited = append(limited, l) }
	c.readLoop(strings.NewReader(strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"` + id + `"}`,
		`{"type":"assistant","error":"rate_limit","session_id":"` + id + `","message":{}}`,
		`{"type":"result","subtype":"success","is_error":true,"terminal_reason":"completed","session_id":"` + id + `"}`, ""}, "\n")))
	if len(limited) != 1 || !limited[0].ResetAt.IsZero() {
		t.Fatalf("limited = %+v", limited)
	}
}

// The 2026-11-02 seven-day shape (F-LIMIT section 5: rateLimitType seven_day,
// resetsAt 1793793600), in the full record shape of the five-hour record.
func TestTranscriptLimitSevenDayShape(t *testing.T) {
	record := strings.NewReplacer("1793188800", "1793793600", `"five_hour"`, `"seven_day"`, "2026-10-28T11:05:38.680Z", "2026-11-02T14:33:01.324Z").Replace(fiveHourRecord(t))
	found, reset := transcriptLimit(writeTranscript(t, record), time.Date(2026, 11, 2, 14, 30, 0, 0, time.UTC))
	if !found || !reset.Equal(time.Unix(1793793600, 0)) {
		t.Fatalf("found=%v reset=%v", found, reset)
	}
}

// With no earlier result, the turn's record runs from the process start (L-11),
// not from the landing or a start marker, and names the prompt its result names.
func TestLimitedTurnRunsFromTheProcessStartAndNamesRequest(t *testing.T) {
	const request = "11111111-1111-4111-8111-111111111111"
	got := make(chan LimitedTurn, 1)
	// Written after the landing, as the app would.
	transcript := writeTranscript(t, strings.Replace(fiveHourRecord(t), "2026-10-28T11:05:38.680Z", time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano), 1))
	p := newPipedClaude(t, func(c *Controller) {
		c.managed = true
		c.transcript = func(string) string { return transcript }
		c.limited = func(l LimitedTurn) { got <- l }
	})
	before := `{"type":"rate_limit_event","rate_limit_info":{},"session_id":"` + scriptedSession + `"}`
	if _, err := p.answers.Write([]byte(before + "\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { p.mu.Lock(); defer p.mu.Unlock(); return len(p.turn.trace.frames) >= 2 })
	landed := make(chan error, 1)
	go func() { landed <- p.Land(context.Background(), request, "mail") }()
	waitFor(t, func() bool { return len(p.drain(t)) > 0 })
	if err := <-landed; err != nil {
		t.Fatal(err)
	}
	started := `{"type":"command_lifecycle","command_uuid":"` + request + `","session_id":"` + scriptedSession + `","state":"started"}`
	result := `{"type":"result","user_message_uuid":"` + request + `","session_id":"` + scriptedSession + `","is_error":false}`
	if _, err := p.answers.Write([]byte(started + "\n" + result + "\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case turn := <-got:
		if turn.RequestID != request || len(turn.Frames) != 4 || string(turn.Frames[0]) != `{"type":"system","subtype":"init","session_id":"`+scriptedSession+`"}` || string(turn.Frames[1]) != before || string(turn.Frames[2]) != started || string(turn.Frames[3]) != result {
			t.Fatalf("turn = request %q, %d frames", turn.RequestID, len(turn.Frames))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no limited turn")
	}
}

// Record timestamps have millisecond precision, so a record written in the
// same millisecond as a later-resolved turn start belongs to the turn; one
// from the millisecond before doesn't.
func TestTranscriptLimitMillisecondBoundary(t *testing.T) {
	at := func(stamp string) string {
		return strings.Replace(fiveHourRecord(t), "2026-10-28T11:05:38.680Z", stamp, 1)
	}
	since := time.Date(2026, 10, 28, 11, 5, 38, 680_500_000, time.UTC)
	if found, _ := transcriptLimit(writeTranscript(t, at("2026-10-28T11:05:38.680Z")), since); !found {
		t.Fatal("a record in the landing's millisecond was excluded")
	}
	if found, _ := transcriptLimit(writeTranscript(t, at("2026-10-28T11:05:38.679Z")), since); found {
		t.Fatal("a record from the previous millisecond was taken for this turn")
	}
}
