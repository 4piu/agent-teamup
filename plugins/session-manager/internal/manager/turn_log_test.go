package manager

import (
	"context"
	"testing"
	"time"

	"encoding/json"

	"github.com/google/uuid"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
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
	submit := func(input string, started bool) string {
		id, err := state.Submit(authorizedContext(), turnlog.Submission{BindingID: pausing.BindingID, NativeSessionID: nativeThread, Trigger: turnlog.TriggerWake,
			NativeInputID: input, NativeKey: input, TextSHA256: digest, TextBytes: size})
		if err != nil {
			t.Fatal(err)
		}
		at := time.Time{}
		if started {
			at = time.Now()
		}
		if err := state.Admit(authorizedContext(), id, nativeTurn, at); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// A stale submission from before, and the turn the stop acts on.
	stale, err := state.Submit(authorizedContext(), turnlog.Submission{BindingID: pausing.BindingID, NativeSessionID: nativeThread, Trigger: turnlog.TriggerWake,
		NativeInputID: "inp_00000000000000000000000004", NativeKey: "inp_00000000000000000000000004", TextSHA256: digest, TextBytes: size})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Uncertain(authorizedContext(), stale, "native_outcome_unknown"); err != nil {
		t.Fatal(err)
	}
	open := submit("inp_00000000000000000000000000", true)
	successfulProjection(t, manager.Mutate(authorizedContext(), stopRequest(pausing)))
	turn, err := state.GetTurn(authorizedContext(), open)
	if err != nil || len(turn.ControlEvents) != 1 || turn.ControlEvents[0].Kind != turnlog.ControlStopTask {
		t.Fatalf("open turn = %+v %v", turn, err)
	}
	if staleTurn, err := state.GetTurn(authorizedContext(), stale); err != nil || len(staleTurn.ControlEvents) != 0 {
		t.Fatalf("a stale record got the stop: %+v %v", staleTurn, err)
	}
	after, err := state.ListTurns(authorizedContext(), pausing.BindingID, 0, 20)
	if err != nil || len(after) != len(before)+2 {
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

func TestRestartWithoutReadersLeavesAnAttemptingMessageUnchanged(t *testing.T) {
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
	if err != nil || after.AttemptState != turnlog.AttemptAttempting || after.Turn.Error != "" || after.Text != "hello worker" {
		t.Fatalf("with no reader the row must stay attempting: %+v %v", after, err)
	}
}

// blockedCodex starts onboarding but never reports an end or an attachment.
type blockedCodex struct{ *fakeNativeController }

func (controller *blockedCodex) WaitTurnTerminal(ctx context.Context, _, _ string) (codex.Turn, error) {
	<-ctx.Done()
	return codex.Turn{}, &codex.ControllerError{Kind: codex.ErrorTimeout, Method: "turn/completed", Message: ctx.Err().Error(), OutcomeUnknown: true, Cause: ctx.Err()}
}

type silentAttach struct{ *fakeEvidence }

func (silentAttach) AwaitAttach(ctx context.Context) (codexproxy.AttachEvidence, error) {
	<-ctx.Done()
	return codexproxy.AttachEvidence{}, ctx.Err()
}

func onboardingTurnOf(t *testing.T, manager *NativeManager, bindingID string) turnlog.Turn {
	t.Helper()
	turns, err := manager.store.ListTurns(authorizedContext(), bindingID, 0, 10)
	if err != nil || len(turns) != 1 || turns[0].Trigger != turnlog.TriggerOnboarding {
		t.Fatalf("turns = %+v %v", turns, err)
	}
	return turns[0]
}

// The manager's own evidence deadline ends a Codex onboarding turn as
// timed_out; the first terminal wins, so a later native end changes nothing.
func TestCodexOnboardingDeadlineEndsTheTurnTimedOut(t *testing.T) {
	manager, state, _ := nativeManagerFixture(t)
	profile, _ := json.Marshal(manager.config.Profiles["default"])
	binding, _, _, err := state.CreateSpawn(authorizedContext(), store.SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("deadline-codex"), ProfileID: "default",
		AdapterID: codex.AdapterID, AdapterVersion: "fixture", SubjectNamespace: "codex", ProfileSnapshot: profile,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = state.Advance(authorizedContext(), testCommand, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	if err = state.SetNativeIdentity(authorizedContext(), testCommand, "codex", nativeThread); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(authorizedContext(), 150*time.Millisecond)
	defer cancel()
	_, _, onboardErr := manager.onboard(ctx, &blockedCodex{&fakeNativeController{}}, silentAttach{&fakeEvidence{}}, testCommand, "native_identity_recorded", nativeThread, false)
	if onboardErr == nil {
		t.Fatal("onboarding succeeded without evidence")
	}
	turn := onboardingTurnOf(t, manager, binding.ID)
	if turn.State != turnlog.StateEnded || turn.Disposition != turnlog.TimedOut || turn.NativeTurnID != nativeTurn {
		t.Fatalf("after the deadline = %+v", turn)
	}
	// First terminal wins.
	if err := state.End(authorizedContext(), turn.TurnID, turnlog.Terminal{Disposition: turnlog.Completed, NativeTerminal: "completed"}); err != nil {
		t.Fatal(err)
	}
	if again := onboardingTurnOf(t, manager, binding.ID); again.Disposition != turnlog.TimedOut {
		t.Fatalf("a later end replaced the first: %+v", again)
	}
}

func claudeOnboardingSetup(t *testing.T, controller *fakeManagedClaudeController) (*NativeManager, string, *fakeClaudeEvidence) {
	t.Helper()
	manager, state, _ := claudeManagerFixture(t)
	profile, _ := json.Marshal(manager.config.Profiles["claude"])
	const session = "123e4567-e89b-12d3-a456-426614174000"
	binding, _, _, err := state.CreateSpawn(authorizedContext(), store.SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("onboarding-claude"), ProfileID: "claude",
		AdapterID: claude.AdapterID, AdapterVersion: "fixture", SubjectNamespace: claude.SubjectNamespace, ProfileSnapshot: profile,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = state.Advance(authorizedContext(), testCommand, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	if err = state.SetNativeIdentity(authorizedContext(), testCommand, claude.SubjectNamespace, session); err != nil {
		t.Fatal(err)
	}
	controller.sessionID = session
	return manager, binding.ID, &fakeClaudeEvidence{binding: binding.ID, member: "mem_00000000000000000000000000", armed: make(chan string, 1)}
}

func TestClaudeOnboardingDeadlineEndsTheTurnTimedOut(t *testing.T) {
	controller := &fakeManagedClaudeController{blockResult: true}
	manager, bindingID, evidence := claudeOnboardingSetup(t, controller)
	ctx, cancel := context.WithTimeout(authorizedContext(), 200*time.Millisecond)
	defer cancel()
	if _, err := manager.onboardClaude(ctx, controller, evidence, testCommand, "native_identity_recorded", controller.sessionID, false); err == nil {
		t.Fatal("onboarding succeeded without a result")
	}
	turn := onboardingTurnOf(t, manager, bindingID)
	if turn.State != turnlog.StateEnded || turn.Disposition != turnlog.TimedOut {
		t.Fatalf("after the deadline = %+v", turn)
	}
	if err := manager.store.End(authorizedContext(), turn.TurnID, turnlog.Terminal{Disposition: turnlog.Completed, NativeTerminal: "success"}); err != nil {
		t.Fatal(err)
	}
	if again := onboardingTurnOf(t, manager, bindingID); again.Disposition != turnlog.TimedOut {
		t.Fatalf("a later end replaced the first: %+v", again)
	}
}

// A queued receipt that does not name this command, session and state is not
// an admission: the turn stays submitted, with the fault recorded.
func TestClaudeOnboardingMismatchedReceiptStaysUncertain(t *testing.T) {
	command := uuid.NewSHA1(claudeOnboardingNamespace, []byte(testCommand)).String()
	const otherID = "00000000-0000-4000-8000-000000000009"
	for name, build := range map[string]func(session string) claude.Receipt{
		"other command": func(session string) claude.Receipt {
			return claude.Receipt{MessageID: otherID, SessionID: session, State: "queued"}
		},
		"other session": func(string) claude.Receipt {
			return claude.Receipt{MessageID: command, SessionID: otherID, State: "queued"}
		},
		"not queued": func(session string) claude.Receipt {
			return claude.Receipt{MessageID: command, SessionID: session, State: "started"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			controller := &fakeManagedClaudeController{}
			manager, bindingID, evidence := claudeOnboardingSetup(t, controller)
			receipt := build(controller.sessionID)
			controller.receiptOverride = &receipt
			ctx, cancel := context.WithTimeout(authorizedContext(), time.Second)
			defer cancel()
			if _, err := manager.onboardClaude(ctx, controller, evidence, testCommand, "native_identity_recorded", controller.sessionID, false); err == nil {
				t.Fatal("onboarding accepted a mismatched receipt")
			}
			turn := onboardingTurnOf(t, manager, bindingID)
			if turn.State != turnlog.StateSubmitted || turn.Error == "" {
				t.Fatalf("mismatched receipt = %+v", turn)
			}
		})
	}
}

// While the Claude onboarding command is running it is the worker's active
// turn: Claude's own start marks it, and a control reaches it.
func TestClaudeOnboardingIsActiveOnceStarted(t *testing.T) {
	controller := &fakeManagedClaudeController{blockResult: true}
	manager, bindingID, evidence := claudeOnboardingSetup(t, controller)
	ctx, cancel := context.WithTimeout(authorizedContext(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := manager.onboardClaude(ctx, controller, evidence, testCommand, "native_identity_recorded", controller.sessionID, false)
		done <- err
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		turns, _ := manager.store.ListTurns(authorizedContext(), bindingID, 0, 5)
		if len(turns) == 1 && turns[0].StartedAt != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the running onboarding command was never marked started: %+v", turns)
		}
		time.Sleep(10 * time.Millisecond)
	}
	manager.recordControl(authorizedContext(), bindingID, turnlog.ControlStopTask, "requested")
	if turn := onboardingTurnOf(t, manager, bindingID); len(turn.ControlEvents) != 1 || turn.State != turnlog.StateSubmitted {
		t.Fatalf("running onboarding = %+v", turn)
	}
	cancel()
	<-done
}
