package opencodeadapter

import (
	"context"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
)

// AT-346 OQ-5 (U-5): OpenCode has taken a mail when the model call is
// accepted, not when OpenCode queues the prompt.

const (
	textFrame      = `data: {"id":"evt_10","created":1793936141100,"type":"session.text.delta","data":{"sessionID":"` + sid + `","delta":"Hi"}}` + "\n\n"
	stepEndedFrame = `data: {"id":"evt_11","created":1793936141200,"type":"session.step.ended","data":{"sessionID":"` + sid + `","tokens":{"input":1,"output":1,"cache":{"read":0,"write":0}}}}` + "\n\n"
	succeededFrame = `data: {"id":"evt_13","created":1793936141300,"type":"session.execution.succeeded","data":{"sessionID":"` + sid + `"}}` + "\n\n"
	stepFailed     = `data: {"id":"evt_11","created":1793936141200,"type":"session.step.failed","data":{"sessionID":"` + sid + `"}}` + "\n\n"
	connected      = `data: {"type":"server.connected","data":{}}` + "\n\n"
)

// turn lands one request and returns the adapter's events and the fake.
func landed(t *testing.T) (*fakeNative, *Adapter, <-chan adapter.Event) {
	t.Helper()
	f := newFake()
	a := fakeAdapter(t, f)
	es, err := a.Start(context.Background(), launch())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Stop(context.Background(), launch().Subject) })
	event(t, es, adapter.Idle)
	event(t, es, adapter.Limits)
	if err = a.Land(context.Background(), "request-1", "mail"); err != nil {
		t.Fatal(err)
	}
	return f, a, es
}

// next reads events until the first of the wanted kinds, returning every kind read.
func next(t *testing.T, es <-chan adapter.Event, stop ...adapter.EventKind) ([]adapter.Event, adapter.Event) {
	t.Helper()
	var seen []adapter.Event
	for {
		select {
		case e := <-es:
			for _, k := range stop {
				if e.Kind == k {
					return seen, e
				}
			}
			seen = append(seen, e)
		case <-time.After(2 * time.Second):
			t.Fatalf("no event of %v; saw %+v", stop, seen)
		}
	}
}

func kindsOf(events []adapter.Event) (out []adapter.EventKind) {
	for _, e := range events {
		out = append(out, e.Kind)
	}
	return out
}

func TestMailIsNotTakenAtDeliveredOrStepStartedAndAFailedTurnDropsIt(t *testing.T) {
	f, _, es := landed(t)
	feedExecutionStream(t, f, connected+enqueuedFrame+startedFrame+deliveredFrame+stepFrame+failedFrame(1793936224212, quota402Error))
	seen, last := next(t, es, adapter.Dropped)
	if last.RequestID != "request-1" {
		t.Fatalf("dropped %+v", last)
	}
	for _, e := range seen {
		if e.Kind == adapter.Taken {
			t.Fatalf("Taken before the refusal: %v", kindsOf(seen))
		}
	}
	// The refusal itself follows, as before.
	if _, e := next(t, es, adapter.Error); e.RequestID != "request-1" {
		t.Fatalf("%+v", e)
	}
}

func TestAnyFailureBeforeAcceptanceDropsTheMail(t *testing.T) {
	f, _, es := landed(t)
	feedExecutionStream(t, f, connected+startedFrame+deliveredFrame+stepFrame+stepFailed+failedFrame(1793936224212, `{"type":"provider.invalid-request","message":"x","status":400}`))
	seen, _ := next(t, es, adapter.Dropped)
	for _, e := range seen {
		if e.Kind == adapter.Taken {
			t.Fatalf("Taken: %v", kindsOf(seen))
		}
	}
	if _, e := next(t, es, adapter.Idle); !e.Failed {
		t.Fatalf("%+v", e)
	}
}

func TestMailIsTakenAtTheFirstOutputFrame(t *testing.T) {
	f, _, es := landed(t)
	feedExecutionStream(t, f, connected+enqueuedFrame+startedFrame+deliveredFrame+stepFrame)
	// Nothing is taken at delivered or step.started.
	if _, e := next(t, es, adapter.Busy); e.Kind != adapter.Busy {
		t.Fatal(e)
	}
	select {
	case e := <-es:
		t.Fatalf("event before any output: %+v", e)
	case <-time.After(150 * time.Millisecond):
	}
	feedExecutionStream(t, f, connected+textFrame+stepEndedFrame+succeededFrame)
	seen, e := next(t, es, adapter.Taken)
	if e.RequestID != "request-1" || len(seen) != 0 && seen[0].Kind == adapter.Idle {
		t.Fatalf("seen=%v taken=%+v", kindsOf(seen), e)
	}
	// Taken once, then the turn's end.
	rest, idle := next(t, es, adapter.Idle)
	for _, r := range rest {
		if r.Kind == adapter.Taken || r.Kind == adapter.Dropped {
			t.Fatalf("repeat: %v", kindsOf(rest))
		}
	}
	if idle.Failed {
		t.Fatalf("%+v", idle)
	}
}

func TestToolPartCountsAsOutput(t *testing.T) {
	f, _, es := landed(t)
	tool := `data: {"id":"evt_10","created":1793936141100,"type":"session.tool.called","data":{"sessionID":"` + sid + `","name":"x"}}` + "\n\n"
	feedExecutionStream(t, f, connected+startedFrame+deliveredFrame+tool)
	if _, e := next(t, es, adapter.Taken); e.RequestID != "request-1" {
		t.Fatalf("%+v", e)
	}
}

func TestSuccessfulEndWithoutOutputTakesTheMail(t *testing.T) {
	f, _, es := landed(t)
	feedExecutionStream(t, f, connected+startedFrame+deliveredFrame+succeededFrame)
	seen, e := next(t, es, adapter.Idle)
	got := kindsOf(seen)
	if len(got) < 2 || got[len(got)-1] != adapter.Taken {
		t.Fatalf("want Taken before the Idle, got %v", got)
	}
	if e.Failed {
		t.Fatal("failed")
	}
}

func TestStopBeforeOutputTakesTheMail(t *testing.T) {
	f, _, es := landed(t)
	interrupted := `data: {"id":"evt_12","created":1793936141400,"type":"session.execution.interrupted","data":{"sessionID":"` + sid + `","reason":"stopped"}}` + "\n\n"
	feedExecutionStream(t, f, connected+startedFrame+deliveredFrame+stepFrame+interrupted)
	seen, _ := next(t, es, adapter.Idle)
	got := kindsOf(seen)
	if got[len(got)-1] != adapter.Taken {
		t.Fatalf("want Taken at the interruption, got %v", got)
	}
}

func TestAMailDeliveredDuringARunningTurnWaitsForItsOwnTurn(t *testing.T) {
	f, a, es := landed(t)
	// Turn one answers request-1; its output is shown, then request-2 is
	// delivered while the turn still runs.
	f.prompts = 0
	feedExecutionStream(t, f, connected+startedFrame+deliveredFrame+textFrame)
	if _, e := next(t, es, adapter.Taken); e.RequestID != "request-1" {
		t.Fatalf("%+v", e)
	}
	a.mu.Lock()
	a.landings["msg_second"] = "request-2"
	a.mu.Unlock()
	second := `data: {"id":"evt_20","created":1793936141500,"type":"session.inbox.delivered","data":{"sessionID":"` + sid + `","inboxID":"msg_second"}}` + "\n\n"
	feedExecutionStream(t, f, connected+second+succeededFrame)
	seen, _ := next(t, es, adapter.Idle)
	for _, e := range seen {
		if e.Kind == adapter.Taken && e.RequestID == "request-2" {
			t.Fatalf("request-2 taken in the first turn: %v", kindsOf(seen))
		}
	}
	// Its own turn: taken at that turn's output.
	feedExecutionStream(t, f, connected+startedFrame+stepFrame+textFrame)
	if _, e := next(t, es, adapter.Taken); e.RequestID != "request-2" {
		t.Fatalf("%+v", e)
	}
}

var _ = opencode.EventFrame

// The old delivered test pinned three rules OQ-5 keeps: a delivered event for
// an unknown inbox ID or another session is ignored, and a repeat counts once.
func TestDeliveredEventsForOtherMessagesAndRepeatsAreIgnored(t *testing.T) {
	f, a, es := landed(t)
	f.events <- opencode.ExecutionEvent{Kind: opencode.EventDelivered, SessionID: sid, InboxID: "msg_other"}
	f.events <- opencode.ExecutionEvent{Kind: opencode.EventDelivered, SessionID: "other", InboxID: "msg_fake"}
	f.events <- opencode.ExecutionEvent{Kind: opencode.EventStarted, SessionID: sid}
	f.events <- opencode.ExecutionEvent{Kind: opencode.EventDelivered, SessionID: sid, InboxID: "msg_fake"}
	f.events <- opencode.ExecutionEvent{Kind: opencode.EventDelivered, SessionID: sid, InboxID: "msg_fake"}
	f.events <- opencode.ExecutionEvent{Kind: opencode.EventSucceeded, SessionID: sid}
	seen, _ := next(t, es, adapter.Idle)
	taken := 0
	for _, e := range seen {
		if e.Kind == adapter.Taken {
			taken++
			if e.RequestID != "request-1" {
				t.Fatalf("%+v", e)
			}
		}
	}
	if taken != 1 {
		t.Fatalf("Taken %d times: %v", taken, kindsOf(seen))
	}
	// The repeat didn't leave the request pending for the next turn.
	a.mu.Lock()
	left := len(a.pendingAsks) + len(a.aheadAsks) + len(a.landings)
	a.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d leftovers", left)
	}
}
