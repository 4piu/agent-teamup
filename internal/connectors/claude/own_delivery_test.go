package claude

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func ownTestPrompt() connectorchat.Prompt {
	return connectorchat.Prompt{BatchID: "bat_00000000000000000000000001", Text: "Teamup mail: 1 message · batch bat_00000000000000000000000001\n\nbody"}
}

func (p *ownDeliveryPort) observeNow(input sessionEventInput) {
	status, err := claudeEventStatus(input.Event, input.Error)
	if err == nil {
		p.observe(input, status)
	}
}

func TestOwnPortAcceptsOnlyCorrelatedRootPromptHook(t *testing.T) {
	prompt := ownTestPrompt()
	entered := make(chan struct{})
	p := newOwnDeliveryPort(testSessionID, "socket", func(_ context.Context, got connectorchat.Prompt) error {
		if got != prompt {
			t.Errorf("submitted = %+v", got)
		}
		close(entered)
		return nil
	})
	result := make(chan localroom.DeliveryResult, 1)
	go func() { result <- p.Submit(context.Background(), prompt, false) }()
	<-entered
	for _, input := range []sessionEventInput{
		{NativeSubject: otherSessionID, Event: "user_prompt_submit", Prompt: ptr(prompt.Text)},
		{NativeSubject: testSessionID, Event: "pre_tool_use", Prompt: ptr(prompt.Text)},
		{NativeSubject: testSessionID, Event: "user_prompt_submit", AgentID: "sub", Prompt: ptr(prompt.Text)},
		{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr("unrelated")},
		{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr(strings.ReplaceAll(prompt.Text, prompt.BatchID, prompt.BatchID+"x"))},
		{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr("quoted " + prompt.Text)},
	} {
		p.observeNow(input)
	}
	select {
	case got := <-result:
		t.Fatalf("uncorrelated hook accepted: %+v", got)
	default:
	}
	p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr(prompt.Text)})
	select {
	case got := <-result:
		if got.Outcome != localroom.DeliveryAccepted {
			t.Fatalf("result = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("matching hook not accepted")
	}
	p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr(prompt.Text)})
}

func TestOwnPortHookCanArriveDuringHandOver(t *testing.T) {
	prompt := ownTestPrompt()
	var p *ownDeliveryPort
	p = newOwnDeliveryPort(testSessionID, "tmux", func(_ context.Context, got connectorchat.Prompt) error {
		p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr(got.Text), PromptID: otherSessionID})
		return nil
	})
	if got := p.Submit(context.Background(), prompt, false); got.Outcome != localroom.DeliveryAccepted || got.NativeID != otherSessionID {
		t.Fatalf("result=%+v", got)
	}
	if got := p.Lookup(context.Background(), connectorchat.LandingBatch{}); got.Outcome != localroom.DeliveryAccepted || got.NativeID != otherSessionID {
		t.Fatalf("looked up receipt=%+v", got)
	}
}

func TestOwnPortOutcomesAndReplay(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want localroom.DeliveryOutcome
	}{
		{"refused", &DriverError{Operation: "connect-socket", DefiniteNoEffect: true, Cause: errors.New("closed")}, localroom.DeliveryRefused},
		{"uncertain write", &DriverError{Operation: "write-message", OutcomeUnknown: true, Cause: errors.New("closed")}, localroom.DeliveryUncertain},
		{"missing hook", nil, localroom.DeliveryUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newOwnDeliveryPort(testSessionID, "socket", func(context.Context, connectorchat.Prompt) error { return tc.err })
			p.receiptTimeout = time.Millisecond
			p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "stop"})
			if got := p.Submit(context.Background(), ownTestPrompt(), false); got.Outcome != tc.want {
				t.Fatalf("result=%+v", got)
			}
			if p.ReplayMode() != localroom.ReplayNewID || p.Lookup(context.Background(), connectorchat.LandingBatch{}).Outcome != localroom.DeliveryUncertain {
				t.Fatal("wrong replay")
			}
		})
	}
	p := newOwnDeliveryPort(testSessionID, "socket", func(context.Context, connectorchat.Prompt) error { t.Fatal("cancelled call handed over"); return nil })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := p.Submit(ctx, ownTestPrompt(), false); got.Outcome != localroom.DeliveryRefused {
		t.Fatalf("cancelled=%+v", got)
	}
}

func TestOwnPortBusyStateCapacityAndTimeout(t *testing.T) {
	for _, route := range []string{"socket", "tmux"} {
		p := newOwnDeliveryPort(testSessionID, route, nil)
		if p.Capacity() != 327680 || p.EncodedSize(ownTestPrompt()) != len(ownTestPrompt().Text) || p.receiptTimeout != 60*time.Second {
			t.Fatal("capacity/timeout")
		}
		if state := p.State(); state.Busy != (route == "socket") || state.CanSteer != (route == "socket") {
			t.Fatalf("unknown state %s=%+v", route, state)
		}
		p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "stop"})
		if p.State().Busy {
			t.Fatalf("idle state %s", route)
		}
		p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "pre_tool_use"})
		if p.State().Busy != (route == "socket") {
			t.Fatalf("busy state %s", route)
		}
	}
}

func TestOwnPortUsesNewestLiveOrRecordedActivity(t *testing.T) {
	p := newOwnDeliveryPort(testSessionID, "socket", nil)
	var traced []string
	p.trace = func(line string) { traced = append(traced, line) }
	t1 := time.Date(2026, 11, 28, 20, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Second)

	p.startTracing()
	p.observeStatus("live", "user_prompt_submit", localroom.AgentStatus{Status: "busy", ObservedAt: &t1})
	p.observeRecord(eventRecord{Status: "idle", ObservedAt: t2, Event: "stop"})
	if p.State().Busy {
		t.Fatal("newer record did not open the gate")
	}
	p.observeStatus("live", "user_prompt_submit", localroom.AgentStatus{Status: "busy", ObservedAt: &t2})
	if !p.State().Busy {
		t.Fatal("equal-time live observation did not win")
	}
	p.observeRecord(eventRecord{Status: "idle", ObservedAt: t1, Event: "stop"})
	if !p.State().Busy {
		t.Fatal("older record replaced newer live observation")
	}
	want := []string{
		"activity unknown at start",
		"activity busy from live user_prompt_submit at 2026-11-28T20:00:00Z",
		"activity idle from record stop at 2026-11-28T20:00:01Z",
		"activity busy from live user_prompt_submit at 2026-11-28T20:00:01Z",
	}
	if strings.Join(traced, "\n") != strings.Join(want, "\n") {
		t.Fatalf("trace = %#v, want %#v", traced, want)
	}
}

func TestOwnPortStartsIdleFromSessionStartRecord(t *testing.T) {
	p := newOwnDeliveryPort(testSessionID, "socket", nil)
	var traced []string
	p.trace = func(line string) { traced = append(traced, line) }
	at := time.Date(2026, 11, 28, 20, 0, 0, 0, time.UTC)
	p.observeRecord(eventRecord{Status: "idle", ObservedAt: at, Event: "session_start_resume"})
	p.startTracing()
	if p.State().Busy {
		t.Fatal("session start record did not open the gate")
	}
	want := "activity idle from record session_start_resume at 2026-11-28T20:00:00Z"
	if len(traced) != 1 || traced[0] != want {
		t.Fatalf("trace = %#v, want %q", traced, want)
	}
}

func TestOwnPortStartsIdleFromLiveSessionStart(t *testing.T) {
	p := newOwnDeliveryPort(testSessionID, "socket", nil)
	connector := &Connector{ownPort: p}
	connector.observeSessionStart("clear")
	if p.State().Busy {
		t.Fatal("live session start did not open the gate")
	}
	p.mu.Lock()
	got := p.activity
	p.mu.Unlock()
	if got == nil || got.source != "live" || got.event != "session_start_clear" || got.status.Status != "idle" {
		t.Fatalf("activity = %+v", got)
	}
}

func TestOwnPortReceiptWaitCountsOnlyIdleTime(t *testing.T) {
	prompt := ownTestPrompt()
	p := newOwnDeliveryPort(testSessionID, "tmux", func(context.Context, connectorchat.Prompt) error { return nil })
	p.receiptTimeout = 150 * time.Millisecond
	p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "stop"})
	result := make(chan localroom.DeliveryResult, 1)
	go func() { result <- p.Submit(context.Background(), prompt, false) }()
	time.Sleep(60 * time.Millisecond)
	p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "pre_tool_use"})
	// Busy for far longer than the timeout: no answer, no second paste.
	select {
	case got := <-result:
		t.Fatalf("busy session ended the wait: %+v", got)
	case <-time.After(400 * time.Millisecond):
	}
	// Idle again: only the remaining ~90 ms of idle time is left.
	p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "stop"})
	select {
	case got := <-result:
		if got.Outcome != localroom.DeliveryUncertain {
			t.Fatalf("result = %+v", got)
		}
	case <-time.After(130 * time.Millisecond):
		// 60 ms idle already counted, so it must end well before another 150 ms.
		t.Fatal("idle time before the busy period did not count")
	}
}

func TestOwnPortBusyThenMatchingHookAccepts(t *testing.T) {
	prompt := ownTestPrompt()
	p := newOwnDeliveryPort(testSessionID, "tmux", func(context.Context, connectorchat.Prompt) error { return nil })
	p.receiptTimeout = 50 * time.Millisecond
	p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "pre_tool_use"})
	result := make(chan localroom.DeliveryResult, 1)
	go func() { result <- p.Submit(context.Background(), prompt, false) }()
	time.Sleep(200 * time.Millisecond)
	p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr(prompt.Text)})
	select {
	case got := <-result:
		if got.Outcome != localroom.DeliveryAccepted {
			t.Fatalf("result = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("hook not accepted after a long busy turn")
	}
}

func TestOwnPortLateHookOfEarlierHandOverIsAcceptedByLookup(t *testing.T) {
	first := ownTestPrompt()
	second := connectorchat.Prompt{BatchID: "bat_00000000000000000000000002", Text: strings.ReplaceAll(first.Text, "0001", "0002")}
	p := newOwnDeliveryPort(testSessionID, "tmux", func(context.Context, connectorchat.Prompt) error { return nil })
	p.receiptTimeout = time.Millisecond
	p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "stop"})
	if got := p.Submit(context.Background(), first, false); got.Outcome != localroom.DeliveryUncertain {
		t.Fatalf("first = %+v", got)
	}
	if got := p.Lookup(context.Background(), connectorchat.LandingBatch{}); got.Outcome != localroom.DeliveryUncertain {
		t.Fatalf("lookup before the hook = %+v", got)
	}
	if got := p.Submit(context.Background(), second, false); got.Outcome != localroom.DeliveryUncertain {
		t.Fatalf("second = %+v", got)
	}
	// The first paste is submitted by the person after both waits ended.
	p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr(first.Text)})
	if got := p.Lookup(context.Background(), connectorchat.LandingBatch{}); got.Outcome != localroom.DeliveryAccepted {
		t.Fatalf("lookup after the late hook = %+v", got)
	}
	p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "stop"})
	// A new batch starts a new lineage: the old hook no longer counts.
	third := connectorchat.Prompt{BatchID: "bat_00000000000000000000000003", Text: strings.ReplaceAll(first.Text, "0001", "0003")}
	if got := p.Submit(context.Background(), third, false); got.Outcome != localroom.DeliveryUncertain {
		t.Fatalf("third = %+v", got)
	}
	if got := p.Lookup(context.Background(), connectorchat.LandingBatch{}); got.Outcome != localroom.DeliveryUncertain {
		t.Fatalf("lookup of a new batch = %+v", got)
	}
}

// A hook that shows an earlier hand-over of the batch accepts it at once, also
// while a later hand-over's wait is running (R-9).
func TestOwnPortEarlierHandOverHookAcceptsWhileALaterWaitRuns(t *testing.T) {
	first := ownTestPrompt()
	second := connectorchat.Prompt{BatchID: "bat_00000000000000000000000002", Text: strings.ReplaceAll(first.Text, "0001", "0002")}
	for _, route := range []string{"tmux", "socket"} {
		t.Run(route, func(t *testing.T) {
			p := newOwnDeliveryPort(testSessionID, route, func(context.Context, connectorchat.Prompt) error { return nil })
			p.receiptTimeout = time.Millisecond
			p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "stop"})
			if got := p.Submit(context.Background(), first, false); got.Outcome != localroom.DeliveryUncertain {
				t.Fatalf("first = %+v", got)
			}
			if got := p.Lookup(context.Background(), connectorchat.LandingBatch{}); got.Outcome != localroom.DeliveryUncertain {
				t.Fatalf("lookup = %+v", got)
			}
			p.receiptTimeout = 30 * time.Second
			result := make(chan localroom.DeliveryResult, 1)
			started := time.Now()
			go func() { result <- p.Submit(context.Background(), second, false) }()
			time.Sleep(100 * time.Millisecond)
			p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr(first.Text)})
			select {
			case got := <-result:
				if got.Outcome != localroom.DeliveryAccepted || time.Since(started) > 5*time.Second {
					t.Fatalf("result = %+v after %v", got, time.Since(started))
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the earlier hand-over's hook did not accept the batch while the later wait ran")
			}
		})
	}
}

// Claude Code joins queued pastes without a newline, so a batch's header may sit
// in the middle of a line of the submitted prompt; it is still accepted (R-9).
func TestOwnPortHeaderInTheMiddleOfALineAccepts(t *testing.T) {
	first := ownTestPrompt()
	second := connectorchat.Prompt{BatchID: "bat_00000000000000000000000002", Text: strings.ReplaceAll(first.Text, "0001", "0002")}
	p := newOwnDeliveryPort(testSessionID, "tmux", func(context.Context, connectorchat.Prompt) error { return nil })
	p.receiptTimeout = time.Millisecond
	p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "stop"})
	if got := p.Submit(context.Background(), first, false); got.Outcome != localroom.DeliveryUncertain {
		t.Fatalf("first = %+v", got)
	}
	joined := "an earlier paste ends here" + first.Text + "\nmore text"
	p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr(joined)})
	if got := p.Lookup(context.Background(), connectorchat.LandingBatch{}); got.Outcome != localroom.DeliveryAccepted {
		t.Fatalf("lookup after a hook with the header mid-line = %+v", got)
	}
	// A prompt that carries another batch's header does not accept this one.
	p2 := newOwnDeliveryPort(testSessionID, "tmux", func(context.Context, connectorchat.Prompt) error { return nil })
	p2.receiptTimeout = time.Millisecond
	p2.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "stop"})
	_ = p2.Submit(context.Background(), first, false)
	p2.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr("x" + second.Text)})
	if got := p2.Lookup(context.Background(), connectorchat.LandingBatch{}); got.Outcome != localroom.DeliveryUncertain {
		t.Fatalf("another batch's header accepted this one: %+v", got)
	}
}
