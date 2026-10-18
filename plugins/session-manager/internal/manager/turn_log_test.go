package manager

import (
	"context"
	"testing"
	"time"

	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

func spawnedCodex(t *testing.T) (*NativeManager, string) {
	t.Helper()
	manager, _, _ := nativeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("turn-log-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	return manager, created.BindingID
}

// Onboarding is a native prompt submission too: it is recorded with the
// correlation the manager actually used, no input ID, and ends with the
// turn's native terminal.
func TestOnboardingIsRecordedAsAnOnboardingTurn(t *testing.T) {
	manager, bindingID := spawnedCodex(t)
	turns, err := manager.store.ListTurns(authorizedContext(), bindingID, 0, 10)
	if err != nil || len(turns) != 1 {
		t.Fatalf("turns = %+v %v", turns, err)
	}
	turn := turns[0]
	if turn.Trigger != turnlog.TriggerOnboarding || turn.OnboardingCorrelation != "teamup-onboarding:"+testCommand || turn.NativeInputID != "" ||
		turn.NativeSessionID != nativeThread || turn.State != turnlog.StateEnded || turn.Disposition != turnlog.Completed || turn.NativeTurnID != nativeTurn || turn.StartedAt == nil {
		t.Fatalf("onboarding turn = %+v", turn)
	}
	if want, _ := turnlog.Digest(onboardingText); turn.TextSHA256 != want {
		t.Fatalf("digest = %q", turn.TextSHA256)
	}
}

// A stop acts on the turn that is open: the event is appended to it, and the
// stop itself creates no turn record.
func TestStopTaskAppendsAControlEventToTheOpenTurn(t *testing.T) {
	manager, state, _, _, pausing := pausingCodexTask(t)
	before, err := state.ListTurns(authorizedContext(), pausing.BindingID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	digest, size := turnlog.Digest("wake")
	open, err := state.Submit(authorizedContext(), turnlog.Submission{BindingID: pausing.BindingID, NativeSessionID: nativeThread, Trigger: turnlog.TriggerWake,
		NativeInputID: "inp_00000000000000000000000000", NativeKey: "inp_00000000000000000000000000", TextSHA256: digest, TextBytes: size})
	if err != nil {
		t.Fatal(err)
	}
	successfulProjection(t, manager.Mutate(authorizedContext(), stopRequest(pausing)))
	turn, err := state.GetTurn(authorizedContext(), open)
	if err != nil || len(turn.ControlEvents) != 1 || turn.ControlEvents[0].Kind != turnlog.ControlStopTask {
		t.Fatalf("open turn = %+v %v", turn, err)
	}
	after, err := state.ListTurns(authorizedContext(), pausing.BindingID, 0, 20)
	if err != nil || len(after) != len(before)+1 {
		t.Fatalf("the stop created a record: %d -> %d", len(before), len(after))
	}
}

func openCodeObserver(t *testing.T) (openCodeTurnObserver, *NativeManager) {
	t.Helper()
	manager, bindingID := spawnedCodex(t)
	return openCodeTurnObserver{manager: manager, bindingID: bindingID, sessionID: nativeThread}, manager
}

// The plugin's wake prompt is recognised by its text, recorded with the
// inbox ID as the native key, started and ended by the run's own events; one
// run end closes every queued input. The user's own typing is not recorded.
func TestOpenCodeRunEventsBecomeTurnRecords(t *testing.T) {
	observer, manager := openCodeObserver(t)
	at := time.Now()
	events := []managedopencode.ExecutionEvent{
		{Kind: managedopencode.EventEnqueued, SessionID: nativeThread, InboxID: "msg_wake1", Text: "Teamup: 1 unread", At: at},
		{Kind: managedopencode.EventEnqueued, SessionID: nativeThread, InboxID: "msg_typed", Text: "please refactor this", At: at},
		{Kind: managedopencode.EventEnqueued, SessionID: "other-session", InboxID: "msg_other", Text: "Teamup: 3 unread", At: at},
		{Kind: managedopencode.EventStarted, SessionID: nativeThread, At: at.Add(time.Second)},
		{Kind: managedopencode.EventEnqueued, SessionID: nativeThread, InboxID: "msg_wake2", Text: "Teamup: 2 unread (1 priority)", At: at.Add(2 * time.Second)},
	}
	for _, event := range events {
		observer.handle(event)
	}
	turns, err := manager.store.ListTurns(authorizedContext(), observer.bindingID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	var wakes []turnlog.Turn
	for _, turn := range turns {
		if turn.Trigger == turnlog.TriggerWake {
			wakes = append(wakes, turn)
		}
	}
	if len(wakes) != 2 {
		t.Fatalf("wake records = %+v", wakes)
	}
	// Newest first: wake2 then wake1.
	if wakes[1].NativeKey != "msg_wake1" || wakes[1].StartedAt == nil || wakes[0].NativeKey != "msg_wake2" || wakes[0].StartedAt != nil || wakes[1].NativeInputID != "" {
		t.Fatalf("wakes = %+v", wakes)
	}
	observer.handle(managedopencode.ExecutionEvent{Kind: managedopencode.EventFailed, SessionID: nativeThread, Error: "provider.invalid-request: bad", At: at.Add(3 * time.Second)})
	for _, id := range []string{wakes[0].TurnID, wakes[1].TurnID} {
		turn, err := manager.store.GetTurn(authorizedContext(), id)
		if err != nil || turn.State != turnlog.StateEnded || turn.Disposition != turnlog.Failed || turn.NativeTerminal != "failed" || turn.Error != "provider.invalid-request: bad" {
			t.Fatalf("after the run: %+v %v", turn, err)
		}
	}
	// An enqueue seen twice (a reconnect replays events) is one record.
	observer.handle(events[0])
	again, _ := manager.store.ListTurns(authorizedContext(), observer.bindingID, 0, 20)
	if len(again) != len(turns) {
		t.Fatalf("a replayed event added a record: %d -> %d", len(turns), len(again))
	}
}

func TestOpenCodeInterruptAndSuccessMapToTheirDispositions(t *testing.T) {
	for kind, want := range map[string]turnlog.Disposition{managedopencode.EventSucceeded: turnlog.Completed, managedopencode.EventInterrupted: turnlog.Cancelled} {
		observer, manager := openCodeObserver(t)
		observer.handle(managedopencode.ExecutionEvent{Kind: managedopencode.EventEnqueued, SessionID: nativeThread, InboxID: "msg_" + kind, Text: "Teamup: 1 unread", At: time.Now()})
		observer.handle(managedopencode.ExecutionEvent{Kind: kind, SessionID: nativeThread, Reason: "user", At: time.Now()})
		turns, _ := manager.store.ListTurns(authorizedContext(), observer.bindingID, 0, 20)
		found := false
		for _, turn := range turns {
			if turn.NativeKey == "msg_"+kind {
				found = true
				if turn.Disposition != want {
					t.Fatalf("%s: %+v", kind, turn)
				}
			}
		}
		if !found {
			t.Fatalf("%s: no record", kind)
		}
	}
}

type endedOpenCodeServer struct{ done chan struct{} }

func (s endedOpenCodeServer) Done() <-chan struct{} { return s.done }
func (s endedOpenCodeServer) WatchExecutions(ctx context.Context, _ func(managedopencode.ExecutionEvent)) error {
	<-ctx.Done()
	return nil
}

// When the server process is gone, every open turn is a lost connection.
func TestOpenCodeServerExitLosesOpenTurns(t *testing.T) {
	observer, manager := openCodeObserver(t)
	observer.handle(managedopencode.ExecutionEvent{Kind: managedopencode.EventEnqueued, SessionID: nativeThread, InboxID: "msg_open", Text: "Teamup: 1 unread", At: time.Now()})
	server := endedOpenCodeServer{done: make(chan struct{})}
	finished := make(chan struct{})
	go func() { observer.watch(server); close(finished) }()
	close(server.done)
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("the observer outlived the server")
	}
	turns, _ := manager.store.ListTurns(authorizedContext(), observer.bindingID, 0, 20)
	for _, turn := range turns {
		if turn.NativeKey == "msg_open" && (turn.State != turnlog.StateEnded || turn.Disposition != turnlog.ConnectionLost) {
			t.Fatalf("open turn after the exit = %+v", turn)
		}
	}
}

func TestRestartReconcilesTheTurnLogWithTheConfiguredReaders(t *testing.T) {
	manager, bindingID := spawnedCodex(t)
	message, err := manager.store.EnqueueDirect(authorizedContext(), store.DirectRequest{BindingID: bindingID, AuthorMemberID: "mem_author", Text: "hello worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.store.BeginDirectAttempt(authorizedContext(), message.Turn.TurnID, nativeThread, message.Turn.NativeInputID, message.Turn.TextSHA256, message.Turn.TextBytes); err != nil {
		t.Fatal(err)
	}
	if err := manager.reconcileTurnLog(authorizedContext()); err != nil {
		t.Fatal(err)
	}
	after, err := manager.store.GetDirect(authorizedContext(), message.Turn.TurnID)
	if err != nil || after.AttemptState != turnlog.AttemptUncertain || after.Turn.Error != turnlog.DeliveryUncertain || after.Text == "" {
		t.Fatalf("after reconcile without a reader: %+v %v", after, err)
	}
}
