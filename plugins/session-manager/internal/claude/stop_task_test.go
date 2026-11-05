package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

// C-3: only the two observed interruption results are normal turn endings.
func TestStopTaskResultObservations(t *testing.T) {
	for _, row := range []struct {
		name, subtype, reason, want string
		isError                     bool
	}{
		{"answer stopped", "error_during_execution", "aborted_streaming", "idle", true},
		{"tool stopped", "error_during_execution", "aborted_tools", "idle", true},
		{"other failure", "error_during_execution", "api_error", "error", true},
		{"different subtype", "error_max_turns", "aborted_tools", "error", true},
		{"successful turn", "success", "completed", "idle", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			events := make(chan string, 1)
			p := newPipedClaude(t, func(c *Controller) {
				c.managed = true
				c.observe = func(kind string, _ error) { events <- kind }
			})
			if _, err := fmt.Fprintf(p.answers, `{"type":"result","session_id":%q,"subtype":%q,"terminal_reason":%q,"is_error":%t,"num_turns":1}`+"\n", scriptedSession, row.subtype, row.reason, row.isError); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-events:
				if got != row.want {
					t.Fatalf("observation %s, want %s", got, row.want)
				}
			case <-time.After(time.Second):
				t.Fatal("no result observation")
			}
			if got := p.NativeFailure(); (got != nil) != (row.want == "error") {
				t.Fatalf("native failure %v for observation %s", got, row.want)
			}
		})
	}
}

// C-2: managed interruption has no Submit delivery ledger or target UUID.
func TestStopTaskNativeControlOutcomes(t *testing.T) {
	for _, outcome := range []string{"success", "error", "timeout"} {
		t.Run(outcome, func(t *testing.T) {
			s := newScriptedClaude(t)
			stop, ok := any(s.Controller).(interface{ AbortTurn(context.Context) error })
			if !ok {
				t.Fatal("native controller has no managed AbortTurn")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- stop.AbortTurn(ctx) }()
			id, request := s.next(t)
			if request["subtype"] != "interrupt" || len(request) != 1 {
				t.Fatalf("request %+v", request)
			}
			if outcome != "timeout" {
				s.answer(t, fmt.Sprintf(`{"type":"control_response","response":{"request_id":%q,"subtype":%q,"error":"not now","response":{"still_queued":["22222222-2222-4222-8222-222222222222"]}}}`, id, outcome))
			}
			err := <-done
			switch outcome {
			case "success":
				if err != nil {
					t.Fatal(err)
				}
			case "error":
				var native *ControllerError
				if !errors.As(err, &native) || native.Message != "not now" {
					t.Fatalf("error %v", err)
				}
			case "timeout":
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("error %v", err)
				}
			}
			s.mu.Lock()
			pending, terminal := len(s.controls), s.terminalErr
			s.mu.Unlock()
			if pending != 0 || terminal != nil {
				t.Fatalf("pending=%d terminal=%v", pending, terminal)
			}
			if outcome == "timeout" {
				// A late success must not fail the still-running controller.
				s.answer(t, fmt.Sprintf(`{"type":"control_response","response":{"request_id":%q,"subtype":"success","response":{"still_queued":[]}}}`, id))
			}
		})
	}
}

func TestStopTaskBoundsALongerCallerDeadline(t *testing.T) {
	w := &boundedWriter{count: -1}
	c := boundedController(w)
	stop, ok := any(c).(interface{ AbortTurn(context.Context) error })
	if !ok {
		t.Fatal("native controller has no managed AbortTurn")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	started := time.Now()
	done := make(chan error, 1)
	go func() { done <- stop.AbortTurn(ctx) }()
	waitFor(t, func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.writes == 1
	})
	w.mu.Lock()
	deadline := w.deadlines[0]
	w.mu.Unlock()
	if delay := deadline.Sub(started); delay < 9*time.Second || delay > 10*time.Second+100*time.Millisecond {
		t.Fatalf("interrupt deadline %v, want 10s even for a longer caller deadline", delay)
	}
	c.mu.Lock()
	var id string
	for key := range c.controls {
		id = key
	}
	c.mu.Unlock()
	response, _ := json.Marshal(map[string]any{"subtype": "success", "request_id": id, "response": map[string]any{"still_queued": []string{}}})
	if err := c.accept(streamEnvelope{Type: "control_response", Response: response}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
