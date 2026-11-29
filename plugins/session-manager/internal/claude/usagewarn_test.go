package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestUsageWarnReadAdmittedBeforeInitAndDuringTurn(t *testing.T) {
	c := newUnstartedClaude(t)
	c.mu.Lock()
	err := c.readyLocked("get_usage")
	c.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.initialized, c.sessionID, c.nativeTurn = true, scriptedSession, true
	err = c.readyLocked("get_usage")
	c.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if c.Activity() != ActivityBusy {
		t.Fatal("read changed turn state")
	}
}

func TestUsageWarnStreamPercentClamped(t *testing.T) {
	ws := usageWindows(json.RawMessage(`{"unifiedWindows":{"five_hour":{"utilization":1.2},"seven_day":{"utilization":-0.2}}}`))
	if len(ws) != 2 || ws[0].UsedPercent != 100 || ws[1].UsedPercent != 0 {
		t.Fatalf("%+v", ws)
	}
}

const usageAnswer = `{"rate_limits":{"five_hour":{"utilization":42,"resets_at":"2026-11-11T01:20:00.123456+02:00"},"seven_day":{"utilization":85,"resets_at":"2026-11-17T12:00:00Z"}}}`

func TestUsageWarnClaudeReadyBusyResultAndIdleReadings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newUnstartedClaude(t)
		readings := make(chan []UsageWindow, 8)
		s.usage = func(ws []UsageWindow) { readings <- ws }
		s.startUsageReadings()
		defer func() { close(s.done); s.usagePoll.Wait() }()
		answer := func() []UsageWindow {
			id, request := s.next(t)
			if request["subtype"] != "get_usage" {
				t.Fatal(request)
			}
			s.answer(t, success(id, usageAnswer))
			return <-readings
		}
		ws := answer()
		if len(ws) != 2 || ws[0].UsedPercent != 42 || ws[1].UsedPercent != 85 || ws[0].Source != "claude.get_usage" || ws[0].ObservedAt.IsZero() || ws[0].ResetsAt.Location() != time.UTC || ws[0].ResetsAt.Nanosecond() != 123456000 {
			t.Fatalf("%+v", ws)
		}
		if s.Activity() != ActivityUnknown {
			t.Fatal("usage initialized session")
		}
		s.answer(t, `{"type":"system","subtype":"init","session_id":"`+scriptedSession+`"}`)
		synctest.Wait()
		s.mu.Lock()
		s.nativeTurn = true
		s.mu.Unlock()
		time.Sleep(5 * time.Minute)
		answer()
		if s.Activity() != ActivityBusy {
			t.Fatal("usage ended native turn")
		}
		s.answer(t, `{"type":"result","subtype":"success","terminal_reason":"end_turn","session_id":"`+scriptedSession+`"}`)
		answer()
		if s.Activity() != ActivityIdle {
			t.Fatal("turn didn't end")
		}
		time.Sleep(5 * time.Minute)
		answer()
		select {
		case frame := <-s.sent:
			t.Fatal("unsolicited frame", frame)
		default:
		}
	})
}

func TestUsageWarnClaudeTimeoutRetriesAndErrorDisables(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newUnstartedClaude(t)
		readings := make(chan []UsageWindow, 8)
		s.usage = func(ws []UsageWindow) { readings <- ws }
		var logs bytes.Buffer
		old := log.Writer()
		log.SetOutput(&logs)
		defer log.SetOutput(old)
		s.startUsageReadings()
		defer func() { close(s.done); s.usagePoll.Wait() }()
		id, _ := s.next(t)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		s.answer(t, success(id, usageAnswer)) // late answer is ignored
		synctest.Wait()
		select {
		case <-readings:
			t.Fatal("published timed-out read")
		default:
		}
		time.Sleep(4*time.Minute + 50*time.Second)
		id, _ = s.next(t)
		s.answer(t, `{"type":"control_response","response":{"subtype":"error","request_id":"`+id+`","error":"unsupported subtype"}}`)
		s.usagePoll.Wait()
		s.usagePoll.Trigger()
		time.Sleep(10 * time.Minute)
		if strings.Count(logs.String(), "Claude usage readings disabled") != 1 {
			t.Fatal(logs.String())
		}
		select {
		case frame := <-s.sent:
			t.Fatal(frame)
		case <-readings:
			t.Fatal("published error")
		default:
		}
		if s.Activity() != ActivityUnknown {
			t.Fatal("read changed state")
		}
	})
}

func TestUsageWarnGetUsageNullAndBadReset(t *testing.T) {
	for _, raw := range []string{
		`{"rate_limits":{"five_hour":{"utilization":142,"resets_at":123},"seven_day":null}}`,
		`{"rate_limits":{"five_hour":{"utilization":142,"resets_at":"bad"},"seven_day":null}}`,
	} {
		ws := getUsageWindows(json.RawMessage(raw))
		if len(ws) != 1 || ws[0].UsedPercent != 100 || !ws[0].ResetsAt.IsZero() {
			t.Fatalf("%+v", ws)
		}
	}
	ws := getUsageWindows(json.RawMessage(`{"rate_limits":{"five_hour":{"utilization":"42"},"seven_day":{"utilization":null}}}`))
	if len(ws) != 0 {
		t.Fatal(ws)
	}
}

func TestUsageWarnRequestCancellationDoesNotChangeSession(t *testing.T) {
	s := newScriptedClaude(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := s.request(ctx, "get_usage", map[string]any{"subtype": "get_usage"})
	if err == nil || s.Activity() != ActivityIdle {
		t.Fatal(err, s.Activity())
	}
}

func TestUsageWarnStreamBadResetAndMissingSibling(t *testing.T) {
	ws := usageWindows(json.RawMessage(`{"unifiedWindows":{"five_hour":{"utilization":0.42,"resetsAt":"unknown"},"seven_day":{"utilization":"not numeric"}}}`))
	if len(ws) != 1 || ws[0].UsedPercent != 42 || !ws[0].ResetsAt.IsZero() {
		t.Fatal(ws)
	}
}

func TestContextUsageBeforeInit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newUnstartedClaude(t)
		reading := make(chan [2]int64, 1)
		startupContext := func(used, window int64) { reading <- [2]int64{used, window} }
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.readStartupContext(startupContext)
		}()
		id, request := s.next(t)
		if request["subtype"] != "get_context_usage" {
			t.Fatal(request)
		}
		s.answer(t, success(id, `{"totalTokens":11025,"maxTokens":1000000}`))
		<-done
		if len(reading) != 1 || <-reading != [2]int64{11025, 1000000} || s.Activity() != ActivityUnknown {
			t.Fatal("missing startup context or session already initialized")
		}
	})
}

func TestContextUsageTimeoutBeforeInit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newUnstartedClaude(t)
		failures := make(chan error, 1)
		s.usageFailure = func(err error) { failures <- err }
		reading := make(chan [2]int64, 1)
		started := time.Now()
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.readStartupContext(func(used, window int64) { reading <- [2]int64{used, window} })
		}()
		_, request := s.next(t)
		if request["subtype"] != "get_context_usage" {
			t.Fatal(request)
		}
		if err := <-failures; !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "get_context_usage") {
			t.Fatalf("startup context timeout trace = %v", err)
		}
		if elapsed := time.Since(started); elapsed != 10*time.Second {
			t.Fatalf("startup context failure arrived after %v, want 10s", elapsed)
		}
		<-done
		if len(reading) != 0 {
			t.Fatal("startup context timeout published an observation")
		}
	})
}
