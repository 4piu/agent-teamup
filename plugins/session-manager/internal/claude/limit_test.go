package claude

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	scan := scanTranscript(path, 0)
	if !scan.found || !scan.reset.Equal(time.Unix(1793188800, 0)) {
		t.Fatalf("scan = %+v", scan)
	}
}

func TestTranscriptLimitFallsBackToQuotaLimitsThenZero(t *testing.T) {
	record := fiveHourRecord(t)
	noParams := strings.Replace(record, `"apiErrorParams":{"rate_limit_info":{"status":"rejected","resetsAt":1793188800,`, `"apiErrorParams":{"rate_limit_info":{"status":"rejected",`, 1)
	if noParams == record {
		t.Fatal("test edit did not apply")
	}
	scan := scanTranscript(writeTranscript(t, noParams), 0)
	if !scan.found || !scan.reset.Equal(time.Unix(1793188800, 0)) {
		t.Fatalf("quotaLimits fallback: %+v", scan)
	}
	none := strings.Replace(noParams, `"quotaLimits":{"status":"rejected","resetsAt":1793188800,`, `"quotaLimits":{"status":"rejected",`, 1)
	scan = scanTranscript(writeTranscript(t, none), 0)
	if !scan.found || !scan.reset.IsZero() {
		t.Fatalf("no reset: %+v", scan)
	}
}

// A turn's records are the bytes after the boundary, whatever their
// timestamps say: two records stamped alike are told apart by position.
func TestTranscriptScanReadsOnlyAfterTheBoundary(t *testing.T) {
	record := fiveHourRecord(t)
	path := writeTranscript(t, `{"type":"user"}`, record)
	first := scanTranscript(path, 0)
	if !first.found || !first.ok {
		t.Fatalf("first scan = %+v", first)
	}
	if again := scanTranscript(path, first.boundary); again.found || again.boundary != first.boundary {
		t.Fatalf("an earlier turn's record was taken for the next turn: %+v", again)
	}
	appendTranscript(t, path, `{"type":"assistant","message":{"content":[]}}`)
	if free := scanTranscript(path, first.boundary); free.found {
		t.Fatalf("a free turn's record was taken for a limit: %+v", free)
	}
	// The same record, same timestamp, appended again: found again.
	appendTranscript(t, path, record)
	second := scanTranscript(path, first.boundary)
	if !second.found || second.boundary <= first.boundary {
		t.Fatalf("second scan = %+v", second)
	}
	if third := scanTranscript(path, second.boundary); third.found {
		t.Fatalf("third scan = %+v", third)
	}
}

func appendTranscript(t *testing.T, path string, lines ...string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
}

func TestTranscriptScanEdges(t *testing.T) {
	record := fiveHourRecord(t)
	// A transcript that doesn't exist yet is empty, and records that appear
	// later are all after the boundary.
	path := filepath.Join(t.TempDir(), "later.jsonl")
	absent := scanTranscript(path, 0)
	if absent.found || !absent.ok || absent.boundary != 0 {
		t.Fatalf("absent = %+v", absent)
	}
	if err := os.WriteFile(path, []byte(record+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if later := scanTranscript(path, absent.boundary); !later.found {
		t.Fatalf("a record in a transcript that appeared later was missed: %+v", later)
	}
	// An unnamed transcript can't be observed.
	if none := scanTranscript("", 0); none.ok || none.found {
		t.Fatalf("no path = %+v", none)
	}
	// A file smaller than the boundary was rewritten: nothing new.
	short := writeTranscript(t, `{"type":"user"}`)
	if shrunk := scanTranscript(short, 1<<20); shrunk.found {
		t.Fatalf("shrunk = %+v", shrunk)
	}
	// Only the newest bytes are read, from a line boundary.
	big := writeTranscript(t, record, `{"type":"x","pad":"`+strings.Repeat("a", maximumTranscriptTail)+`"}`, record)
	if got := scanTranscript(big, 0); !got.found {
		t.Fatalf("a record in the newest bytes was missed: %+v", got)
	}
	old := writeTranscript(t, record, `{"type":"x","pad":"`+strings.Repeat("a", maximumTranscriptTail)+`"}`)
	if got := scanTranscript(old, 0); got.found {
		t.Fatalf("a record older than the bounded tail was read: %+v", got)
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
		c.turn.offsetKnown = true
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
	c.turn.offsetKnown = true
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
	scan := scanTranscript(writeTranscript(t, record), 0)
	if !scan.found || !scan.reset.Equal(time.Unix(1793793600, 0)) {
		t.Fatalf("scan = %+v", scan)
	}
}

// With no earlier result, the turn's record runs from the process start (L-11),
// not from the landing or a start marker, and names the prompt its result names.
func TestLimitedTurnRunsFromTheProcessStartAndNamesRequest(t *testing.T) {
	const request = "11111111-1111-4111-8111-111111111111"
	got := make(chan LimitedTurn, 1)
	// The transcript exists, empty, when the app says init; the record is
	// written after the landing, as the app would.
	transcript := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(transcript, nil, 0o600); err != nil {
		t.Fatal(err)
	}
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
	appendTranscript(t, transcript, fiveHourRecord(t))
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

// The AT-291 acceptance failure: a refused turn and the free turn that follows
// it, with every transcript record carrying one and the same timestamp (the
// refusal and the turn's end fall in one millisecond when the app answers
// fast). The free turns are not limited; the refused ones are.
func TestFreeTurnAfterRefusalIsNotLimitedWhateverTheTimestamps(t *testing.T) {
	ids := []string{"11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333", "44444444-4444-4444-8444-444444444444"}
	// The transcript already holds a refusal when the app starts (an older
	// process's), so the first turn is free.
	refused := []bool{false, true, true, false}
	record := strings.Replace(fiveHourRecord(t), "2026-10-28T11:05:38.680Z", "2026-11-06T01:37:34.585Z", 1)
	transcript := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(transcript, []byte(`{"type":"user"}`+"\n"+record+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []string
	idle := make(chan struct{}, 4)
	p := newPipedClaude(t, func(c *Controller) {
		c.managed = true
		c.transcript = func(string) string { return transcript }
		c.baselineTranscript()
		c.limited = func(l LimitedTurn) {
			mu.Lock()
			got = append(got, "limited:"+l.RequestID)
			mu.Unlock()
			idle <- struct{}{}
		}
		c.observe = func(kind string, _ error) {
			if kind == "idle" {
				mu.Lock()
				got = append(got, "idle")
				mu.Unlock()
				idle <- struct{}{}
			}
		}
	})
	for i, id := range ids {
		if err := p.Land(context.Background(), id, "mail"); err != nil {
			t.Fatal(err)
		}
		p.drain(t)
		if refused[i] {
			appendTranscript(t, transcript, record)
		}
		if _, err := p.answers.Write([]byte(`{"type":"result","user_message_uuid":"` + id + `","session_id":"` + scriptedSession + `","is_error":false}` + "\n")); err != nil {
			t.Fatal(err)
		}
		select {
		case <-idle:
		case <-time.After(2 * time.Second):
			t.Fatalf("turn %d did not end", i)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"idle", "limited:" + ids[1], "limited:" + ids[2], "idle"}
	for i := range want {
		if i >= len(got) || got[i] != want[i] {
			t.Fatalf("turn results = %v, want %v", got, want)
		}
	}
}

// A second system init (the recorded app-started path writes one) must not
// move the boundary past the records of the turn in progress.
func TestRepeatedInitKeepsTheTurnsRecords(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	transcript := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(transcript, []byte(fiveHourRecord(t)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := make(chan LimitedTurn, 1)
	p := newPipedClaude(t, func(c *Controller) {
		c.managed = true
		c.transcript = func(string) string { return transcript }
		c.baselineTranscript()
		c.limited = func(l LimitedTurn) { got <- l }
	})
	if err := p.Land(context.Background(), id, "mail"); err != nil {
		t.Fatal(err)
	}
	p.drain(t)
	appendTranscript(t, transcript, fiveHourRecord(t))
	init := `{"type":"system","subtype":"init","session_id":"` + scriptedSession + `"}`
	result := `{"type":"result","user_message_uuid":"` + id + `","session_id":"` + scriptedSession + `","is_error":false}`
	if _, err := p.answers.Write([]byte(init + "\n" + result + "\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("a repeated init discarded the turn's limit record")
	}
}

// The baseline is fixed by Launch before the app runs, so the first turn's own
// refusal is never taken for history, and a refusal already in the transcript
// is (AT-291 review: a baseline read after init could swallow the first turn's
// record). The app here is a shell script that, on the landed prompt, appends
// the limit record (when asked to) and ends the turn.
func TestLaunchBaselineKeepsFirstTurnRecordAndExcludesHistory(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	for _, mode := range []string{"first-turn-refuses", "first-turn-free-with-historical-refusal", "app-records-refusal-at-startup"} {
		refuses := mode != "first-turn-free-with-historical-refusal"
		name := mode
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			transcript := filepath.Join(dir, "session.jsonl")
			record := filepath.Join(dir, "record.json")
			if err := os.WriteFile(transcript, []byte(fiveHourRecord(t)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(record, []byte(fiveHourRecord(t)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			appendRecord, atStart := "true", ""
			switch mode {
			case "first-turn-refuses":
				appendRecord = `cat "$REC" >> "$T"`
			case "app-records-refusal-at-startup":
				// The app's own record, written before it says init: after
				// the baseline Launch took before starting it.
				atStart = "cat \"$REC\" >> \"$T\"\n"
			}
			script := filepath.Join(dir, "app.sh")
			body := "#!/bin/sh\n" + atStart + "printf '%s\\n' '{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"" + scriptedSession + "\"}'\nread line\nid=$(printf '%s' \"$line\" | sed 's/.*\"uuid\":\"\\([^\"]*\\)\".*/\\1/')\n" + appendRecord + "\nprintf '{\"type\":\"result\",\"user_message_uuid\":\"%s\",\"session_id\":\"" + scriptedSession + "\",\"is_error\":false}\\n' \"$id\"\nexec sleep 600\n"
			if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
				t.Fatal(err)
			}
			outcome := make(chan string, 2)
			controller, err := Launch(context.Background(), LaunchOptions{
				Executable: script, Directory: dir, ExpectedSessionID: scriptedSession, CloseGrace: 300 * time.Millisecond, Managed: true,
				Environment: []string{"PATH=" + os.Getenv("PATH"), "T=" + transcript, "REC=" + record},
				Transcript:  func(string) string { return transcript },
				Limited:     func(LimitedTurn) { outcome <- "limited" },
				Observe: func(kind string, _ error) {
					if kind == "idle" {
						outcome <- "idle"
					}
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer controller.Close(context.Background())
			if err := controller.Land(context.Background(), id, "mail"); err != nil {
				t.Fatal(err)
			}
			want := "idle"
			if refuses {
				want = "limited"
			}
			select {
			case got := <-outcome:
				if got != want {
					t.Fatalf("first turn = %s, want %s", got, want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the turn did not end")
			}
		})
	}
}
