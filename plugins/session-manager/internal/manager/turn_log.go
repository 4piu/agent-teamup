package manager

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

// onboardingRecord is the turn record of one onboarding submission. Every
// method is safe on the zero value, so recording never changes onboarding.
type onboardingRecord struct {
	manager *NativeManager
	id      string
}

// beginOnboardingRecord writes the onboarding turn record before the native
// call. Onboarding has no input ID: it is known by the correlation the
// manager actually submits with.
func (manager *NativeManager) beginOnboardingRecord(ctx context.Context, commandID, nativeSessionID, correlation, text string) onboardingRecord {
	journal, found, err := manager.store.Journal(ctx, commandID)
	if err != nil || !found {
		return onboardingRecord{}
	}
	digest, size := turnlog.Digest(text)
	id, err := manager.store.Submit(ctx, turnlog.Submission{
		BindingID: journal.BindingID, NativeSessionID: nativeSessionID, Trigger: turnlog.TriggerOnboarding,
		OnboardingCorrelation: correlation, NativeKey: correlation, TextSHA256: digest, TextBytes: size,
	})
	if err != nil {
		return onboardingRecord{}
	}
	return onboardingRecord{manager: manager, id: id}
}

func (record onboardingRecord) active() bool { return record.manager != nil && record.id != "" }

func (record onboardingRecord) admitted(ctx context.Context, nativeTurnID string, started bool) {
	if !record.active() {
		return
	}
	at := time.Time{}
	if started {
		at = time.Now()
	}
	persist, cancel := persistenceContext(ctx)
	defer cancel()
	_ = record.manager.store.Admit(persist, record.id, nativeTurnID, at)
}

// started marks the onboarding turn running, with no claim of admission.
func (record onboardingRecord) started(ctx context.Context) {
	if !record.active() {
		return
	}
	persist, cancel := persistenceContext(ctx)
	defer cancel()
	_ = record.manager.store.Started(persist, record.id, time.Now())
}

func (record onboardingRecord) rejected(ctx context.Context, reason string) {
	if !record.active() {
		return
	}
	persist, cancel := persistenceContext(ctx)
	defer cancel()
	_ = record.manager.store.Reject(persist, record.id, reason)
}

func (record onboardingRecord) uncertain(ctx context.Context, message string) {
	if !record.active() {
		return
	}
	persist, cancel := persistenceContext(ctx)
	defer cancel()
	_ = record.manager.store.Uncertain(persist, record.id, message)
}

func (record onboardingRecord) ended(ctx context.Context, terminal turnlog.Terminal) {
	if !record.active() {
		return
	}
	if terminal.At.IsZero() {
		terminal.At = time.Now()
	}
	persist, cancel := persistenceContext(ctx)
	defer cancel()
	_ = record.manager.store.End(persist, record.id, terminal)
}

// deadline records that the manager's own evidence deadline ended the wait for
// the native end. A wait that was only cancelled (the onboarding stopped for
// another reason) records nothing, and the first terminal always wins.
func (record onboardingRecord) deadline(ctx context.Context) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		record.ended(context.Background(), turnlog.Terminal{Disposition: turnlog.TimedOut, Error: "the manager's evidence deadline elapsed before the native end", At: time.Now()})
	}
}

// endedCodex records a Codex turn's native end.
func (record onboardingRecord) endedCodex(ctx context.Context, turn codex.Turn) {
	message, kind := turn.FailureInfo()
	disposition, native := turnlog.FromCodex(turn.Status, kind)
	record.ended(ctx, turnlog.Terminal{Disposition: disposition, NativeTerminal: native, Error: message})
}

// onboardingFault records why a native submission failed: a definite
// pre-effect refusal is a rejection, anything else leaves it uncertain.
func (record onboardingRecord) fault(ctx context.Context, definiteNoEffect bool, code, message string) {
	if definiteNoEffect {
		record.rejected(ctx, code)
		return
	}
	record.uncertain(ctx, message)
}

// recordControl appends a control event to the worker's open turns. A control
// is not a turn: with no open turn it records nothing.
func (manager *NativeManager) recordControl(ctx context.Context, bindingID, kind, result string) {
	persist, cancel := persistenceContext(ctx)
	defer cancel()
	_ = manager.store.Control(persist, bindingID, kind, result)
}

// openCodeWakePattern recognises the content-free unread summary that
// Teamup's OpenCode wake submits. OpenCode's plugin sends wakes without an ID,
// so the observed prompt text is the only way to tell one from the user's
// own typing, and the record is derived from it.
var openCodeWakePattern = regexp.MustCompile(`^Teamup: \d+ unread`)

// openCodeTurnObserver turns the owned server's event stream into turn
// records: a wake prompt the plugin enqueued, when its run started, and how
// the run ended. One run end closes every input that was queued behind it.
type openCodeTurnObserver struct {
	manager   *NativeManager
	bindingID string
	sessionID string
}

func (observer openCodeTurnObserver) handle(event managedopencode.ExecutionEvent) {
	if event.SessionID != observer.sessionID {
		return
	}
	ctx := context.Background()
	store := observer.manager.store
	persist, cancel := persistenceContext(ctx)
	defer cancel()
	switch event.Kind {
	case managedopencode.EventEnqueued:
		if !openCodeWakePattern.MatchString(event.Text) {
			return
		}
		digest, size := turnlog.Digest(event.Text)
		id, err := store.Submit(persist, turnlog.Submission{
			BindingID: observer.bindingID, NativeSessionID: observer.sessionID, Trigger: turnlog.TriggerWake,
			NativeKey: event.InboxID, TextSHA256: digest, TextBytes: size,
		})
		if err == nil && id != "" {
			_ = store.Admit(persist, id, "", time.Time{})
		}
	case managedopencode.EventStarted:
		_ = store.StartOpenForSession(persist, observer.bindingID, observer.sessionID, event.At)
	case managedopencode.EventSucceeded, managedopencode.EventFailed, managedopencode.EventInterrupted:
		outcome := event.Kind
		disposition, native := turnlog.FromOpenCode(outcome)
		message := event.Error
		if event.Kind == managedopencode.EventInterrupted && event.Reason != "" {
			native += "/" + event.Reason
		}
		_, _ = store.EndOpenForSession(persist, observer.bindingID, observer.sessionID, turnlog.Terminal{
			Disposition: disposition, NativeTerminal: native, Error: message, At: event.At,
		})
	}
}

// watch follows the server's events until its process exits. When the
// process is gone, every turn still open is a lost connection.
func (observer openCodeTurnObserver) watch(controller interface {
	WatchExecutions(context.Context, func(managedopencode.ExecutionEvent)) error
	Done() <-chan struct{}
}) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-controller.Done()
		cancel()
	}()
	for ctx.Err() == nil {
		_ = controller.WatchExecutions(ctx, observer.handle)
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	persist, stop := persistenceContext(context.Background())
	defer stop()
	_, _ = observer.manager.store.EndOpenForSession(persist, observer.bindingID, observer.sessionID, turnlog.Terminal{
		Disposition: turnlog.ConnectionLost, Error: "the OpenCode server exited before the run ended", At: time.Now(),
	})
}

// watchOpenCodeTurns starts the turn observer for a worker's retained
// OpenCode server. A controller without an event stream is not observed.
func (manager *NativeManager) watchOpenCodeTurns(bindingID string, controller any) {
	watcher, ok := controller.(interface {
		WatchExecutions(context.Context, func(managedopencode.ExecutionEvent)) error
		Done() <-chan struct{}
	})
	if !ok {
		return
	}
	ctx, cancel := persistenceContext(context.Background())
	binding, err := manager.store.Get(ctx, bindingID)
	cancel()
	if err != nil || binding.NativeLocator == "" {
		return
	}
	observer := openCodeTurnObserver{manager: manager, bindingID: bindingID, sessionID: binding.NativeLocator}
	go observer.watch(watcher)
}

// control appends a control event to this onboarding turn only.
func (record onboardingRecord) control(ctx context.Context, kind string) {
	if !record.active() {
		return
	}
	persist, cancel := persistenceContext(ctx)
	defer cancel()
	_ = record.manager.store.ControlTurn(persist, record.id, kind, "requested")
}

// finishCopilot records the in-line end of a Copilot onboarding prompt.
func (record onboardingRecord) finishCopilot(result acp.PromptResult, err error) {
	if !record.active() {
		return
	}
	ctx := context.Background()
	if err != nil {
		native, ok := acp.AsControllerError(err)
		switch {
		case !ok:
			record.uncertain(ctx, err.Error())
		case native.DefiniteNoEffect && !native.OutcomeUnknown:
			record.rejected(ctx, "native_not_executed")
		case native.Kind == acp.ErrorRemote:
			record.ended(ctx, turnlog.Terminal{Disposition: turnlog.Failed, NativeTerminal: "jsonrpc_error", Error: native.Message})
		case native.Kind == acp.ErrorTimeout:
			record.ended(ctx, turnlog.Terminal{Disposition: turnlog.TimedOut, Error: native.Message})
		case native.Kind == acp.ErrorTransport:
			record.ended(ctx, turnlog.Terminal{Disposition: turnlog.ConnectionLost, Error: native.Message})
		default:
			record.uncertain(ctx, native.Message)
		}
		return
	}
	if result.StopReason == "" {
		return
	}
	switch result.CancelRequested {
	case "deadline":
		record.control(ctx, turnlog.ControlDeadlineCancel)
	case "explicit":
		record.control(ctx, turnlog.ControlCancel)
	}
	disposition, native := turnlog.FromACP(result.StopReason, result.CancelRequested == "explicit", result.CancelRequested == "deadline")
	record.ended(ctx, turnlog.Terminal{Disposition: disposition, NativeTerminal: native})
}

// recordBridgeTurns makes a managed ACP bridge write the worker's turn
// records. A bridge without a recorder is left as it is.
func (manager *NativeManager) recordBridgeTurns(bridge any, bindingID string) {
	recorder, ok := bridge.(interface {
		SetRecorder(turnlog.Recorder, string)
	})
	if ok {
		recorder.SetRecorder(manager.store, bindingID)
	}
}

// SetTurnReaders names the native-history readers a restart uses to settle
// open turn records, by adapter ID. Without a reader a restart settles only
// what needs none: waiting messages of removed workers, and the delivery of a
// direct message whose native effect cannot be told.
func (manager *NativeManager) SetTurnReaders(readers turnlog.Reconciliation) {
	manager.mu.Lock()
	manager.turnReaders = readers
	manager.mu.Unlock()
}

func (manager *NativeManager) reconcileTurnLog(ctx context.Context) error {
	manager.mu.Lock()
	readers := manager.turnReaders
	manager.mu.Unlock()
	_, err := manager.store.Reconcile(ctx, readers)
	return err
}

// sessionSettle is the state of the settlement pass running for one native session.
type sessionSettle struct{ again bool }

// SettleClaudeSession settles the submitted records of one Claude native session against its transcript, once: records the
// transcript shows ended, or absorbed into a turn that has ended, are ended; a record that is still running is left as it
// is. Calls for one session that arrive during a pass are coalesced into one follow-up pass. A record the transcript has
// not caught up on is settled at the next turn end of the session or at the next start.
func (manager *NativeManager) SettleClaudeSession(bindingID, nativeSessionID string) {
	key := bindingID + "\x00" + nativeSessionID
	manager.settleMu.Lock()
	if running := manager.settling[key]; running != nil {
		running.again = true
		manager.settleMu.Unlock()
		return
	}
	if manager.settling == nil {
		manager.settling = map[string]*sessionSettle{}
	}
	state := &sessionSettle{}
	manager.settling[key] = state
	manager.settleMu.Unlock()
	for {
		manager.settleClaudeSessionOnce(bindingID, nativeSessionID)
		manager.settleMu.Lock()
		if !state.again {
			delete(manager.settling, key)
			manager.settleMu.Unlock()
			return
		}
		state.again = false
		manager.settleMu.Unlock()
	}
}

func (manager *NativeManager) settleClaudeSessionOnce(bindingID, nativeSessionID string) {
	manager.mu.Lock()
	readers := manager.turnReaders
	manager.mu.Unlock()
	ctx, cancel := persistenceContext(context.Background())
	defer cancel()
	_, _ = manager.store.SettleOpenForSession(ctx, bindingID, nativeSessionID, readers)
}

// settlingRecorder passes everything to the turn recorder, and after a native turn's end has been recorded it asks for
// that session's other open records to be settled. It is installed by the Claude runtime, so the driver and the generic
// recorder interface do not change.
type settlingRecorder struct {
	turnlog.Recorder
	settle                     func(bindingID, nativeSessionID string)
	bindingID, nativeSessionID string
}

func (recorder settlingRecorder) End(ctx context.Context, turnID string, terminal turnlog.Terminal) error {
	err := recorder.Recorder.End(ctx, turnID, terminal)
	// A lost connection is no native turn end: the transcript has nothing to add.
	if err == nil && recorder.settle != nil && terminal.Disposition != turnlog.ConnectionLost {
		recorder.settle(recorder.bindingID, recorder.nativeSessionID)
	}
	return err
}
