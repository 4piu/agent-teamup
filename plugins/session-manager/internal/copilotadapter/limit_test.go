package copilotadapter

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

// F-LIMIT3's refused-turn records (Copilot 1.0.105), the ones the adapter
// reads: user.message, then session.error naming it.
const (
	userLine  = `{"type":"user.message","data":{"content":"hi","messageId":"768c6dc4-f60a-43cd-a500-ceedef30462c"},"id":"a","timestamp":"2026-11-06T06:30:25.138Z"}`
	turnStart = `{"type":"assistant.turn_start","data":{"turnId":"0"},"id":"b","timestamp":"2026-11-06T06:30:25.139Z"}`
	turnEnd   = `{"type":"assistant.turn_end","data":{"turnId":"0"},"id":"c","timestamp":"2026-11-06T06:31:26.343Z"}`
	rateLine  = `{"type":"session.error","data":{"errorType":"rate_limit","message":"Failed to get response","statusCode":429,"originatingMessageId":"768c6dc4-f60a-43cd-a500-ceedef30462c"},"id":"d","timestamp":"2026-11-06T06:31:26.343Z"}`
	quotaLine = `{"type":"session.error","data":{"errorType":"quota","errorCode":"quota_exceeded","message":"x","originatingMessageId":"768c6dc4-f60a-43cd-a500-ceedef30462c"},"id":"d"}`
	queryLine = `{"type":"session.error","data":{"errorType":"query","message":"400 secret words","statusCode":400,"originatingMessageId":"768c6dc4-f60a-43cd-a500-ceedef30462c"},"id":"d"}`
	otherLine = `{"type":"session.error","data":{"errorType":"rate_limit","message":"x","statusCode":429,"originatingMessageId":"another-message"},"id":"d"}`
	quotaCode = `{"type":"session.error","data":{"errorType":"authorization","errorCode":"billing_not_configured","message":"x","originatingMessageId":"768c6dc4-f60a-43cd-a500-ceedef30462c"},"id":"d"}`
)

func nl(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

// runTurn lands one message on a worker whose log holds before at the start,
// whose prompt appends add (and may then truncate or lock the log), and
// returns the event that ends the turn.
func runTurn(t *testing.T, before *string, add string, env map[string]string) adapter.Event {
	t.Helper()
	home := t.TempDir()
	t.Setenv("COPILOT_HOME", home)
	path := filepath.Join(home, "session-state", ownedID, "events.jsonl")
	if before != nil {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(*before), 0600); err != nil {
			t.Fatal(err)
		}
	} else if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COPILOT_ADAPTER_FIXTURE_APPEND_TO", path)
	t.Setenv("COPILOT_ADAPTER_FIXTURE_APPEND_DATA", add)
	for k, v := range env {
		t.Setenv(k, v)
	}
	a, events, _ := startedAdapter(t, false)
	if err := a.Land(context.Background(), "request-1", "hello"); err != nil {
		t.Fatal(err)
	}
	takeEvent(t, events, adapter.Busy)
	takeEvent(t, events, adapter.Taken)
	select {
	case e := <-events:
		return e
	case <-time.After(3 * time.Second):
		t.Fatal("the turn never ended")
	}
	return adapter.Event{}
}

func TestARefusedTurnIsLimitedWithItsLines(t *testing.T) {
	for name, errLine := range map[string]string{"rate_limit": rateLine, "quota": quotaLine} {
		t.Run(name, func(t *testing.T) {
			lines := []string{userLine, turnStart, turnEnd, errLine}
			e := runTurn(t, nil, nl(lines...), nil)
			if e.Kind != adapter.Limited || e.RequestID != "request-1" || !e.ResetAt.IsZero() {
				t.Fatalf("%+v", e)
			}
			if len(e.RawFrames) != 4 {
				t.Fatalf("frames=%d", len(e.RawFrames))
			}
			for i, l := range lines {
				if string(e.RawFrames[i]) != l {
					t.Fatalf("frame %d=%s", i, e.RawFrames[i])
				}
			}
		})
	}
}

func TestOnlyTheTurnsOwnLinesAreRead(t *testing.T) {
	old := nl(`{"type":"session.start","data":{}}`, `{"type":"user.message","data":{"messageId":"older"}}`, otherLine)
	e := runTurn(t, &old, nl(userLine, turnStart, turnEnd, rateLine), nil)
	if e.Kind != adapter.Limited || len(e.RawFrames) != 4 {
		t.Fatalf("%+v", e)
	}
}

func TestAnotherErrorTypeIsIdleWithItsOnRecordNote(t *testing.T) {
	cases := map[string]struct{ line, note string }{
		"query": {queryLine, "Copilot reported an error: query · HTTP 400"},
		"code":  {quotaCode, "Copilot reported an error: authorization · billing_not_configured"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := runTurn(t, nil, nl(userLine, turnStart, turnEnd, c.line), nil)
			if e.Kind != adapter.Idle || e.TraceNote != c.note || !e.Failed {
				t.Fatalf("%+v", e)
			}
		})
	}
}

func TestAnErrorForAnotherMessageIsIdle(t *testing.T) {
	e := runTurn(t, nil, nl(userLine, turnStart, turnEnd, otherLine), nil)
	if e.Kind != adapter.Idle || e.TraceNote != "" || e.Failed {
		t.Fatalf("%+v", e)
	}
}

func TestACleanTurnIsIdle(t *testing.T) {
	e := runTurn(t, nil, nl(userLine, turnStart, turnEnd), nil)
	if e.Kind != adapter.Idle || e.TraceNote != "" || e.Failed {
		t.Fatalf("%+v", e)
	}
}

func TestNoLogBeforeThePromptCountsAsSizeZero(t *testing.T) {
	home := t.TempDir()
	t.Setenv("COPILOT_HOME", home)
	path := filepath.Join(home, "session-state", ownedID, "events.jsonl")
	// The directory appears with the session; the log itself only with the turn.
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	m := markLog(ownedID)
	if !m.ok || m.start != 0 {
		t.Fatalf("%+v", m)
	}
	if err := os.WriteFile(path, []byte(nl(userLine, rateLine)), 0600); err != nil {
		t.Fatal(err)
	}
	if e := m.judge("r"); e.Kind != adapter.Limited || len(e.RawFrames) != 2 {
		t.Fatalf("%+v", e)
	}
}

func TestALogThatCannotBeReadBeforeThePromptIsJudgedByTheAnswer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("COPILOT_HOME", home)
	// A directory where the log should be.
	if err := os.MkdirAll(filepath.Join(home, "session-state", ownedID, "events.jsonl"), 0700); err != nil {
		t.Fatal(err)
	}
	e := runTurn2(t, home)
	if e.Kind != adapter.Idle || e.TraceNote != unreadableLogNote {
		t.Fatalf("%+v", e)
	}
}

// runTurn2 lands a message on a worker whose COPILOT_HOME is already set up.
func runTurn2(t *testing.T, home string) adapter.Event {
	t.Helper()
	a, events, _ := startedAdapter(t, false)
	if err := a.Land(context.Background(), "request-1", "hello"); err != nil {
		t.Fatal(err)
	}
	takeEvent(t, events, adapter.Busy)
	takeEvent(t, events, adapter.Taken)
	select {
	case e := <-events:
		return e
	case <-time.After(3 * time.Second):
		t.Fatal("the turn never ended")
	}
	return adapter.Event{}
}

func TestALogThatCannotBeReadAfterThePromptIsJudgedByTheAnswer(t *testing.T) {
	before := nl(`{"type":"session.start","data":{}}`)
	e := runTurn(t, &before, nl(userLine, rateLine), map[string]string{"COPILOT_ADAPTER_FIXTURE_UNREADABLE": "1"})
	if e.Kind != adapter.Idle || e.TraceNote != unreadableLogNote {
		t.Fatalf("%+v", e)
	}
}

func TestALogShorterThanItsStartingPointIsJudgedByTheAnswer(t *testing.T) {
	before := nl(`{"type":"session.start","data":{}}`, `{"type":"x","data":{}}`)
	e := runTurn(t, &before, "", map[string]string{"COPILOT_ADAPTER_FIXTURE_TRUNCATE": "1"})
	if e.Kind != adapter.Idle || e.TraceNote != unreadableLogNote {
		t.Fatalf("%+v", e)
	}
}

func TestALastLineWithoutItsNewlineIsNotRead(t *testing.T) {
	// The error line is incomplete: the turn is judged without it.
	e := runTurn(t, nil, nl(userLine, turnStart, turnEnd)+rateLine, nil)
	if e.Kind != adapter.Idle || e.TraceNote != "" {
		t.Fatalf("%+v", e)
	}
}

func TestTheTraceKeepsTheNewestLinesWithinTheCap(t *testing.T) {
	big := `{"type":"x","pad":"` + strings.Repeat("a", 100<<10) + `"}`
	lines := [][]byte{[]byte(big), []byte(big), []byte(big), []byte(rateLine)}
	got := capTrace(lines)
	size := 0
	for _, g := range got {
		size += len(g)
	}
	if size > maximumTurnTrace || string(got[len(got)-1]) != rateLine || len(got) != 3 {
		t.Fatalf("len=%d size=%d", len(got), size)
	}
	var _ json.RawMessage = got[0]
}
