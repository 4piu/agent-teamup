package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

// C3: a BYOC bridge reports ready before any core session, joins explicitly,
// and reattaches an enrolled conversation once at startup. The bridge serves
// one plugin-verified session for its whole life; its native delivery is
// addressed to that session, so attachment replacement never reroutes input.

const (
	byocSetupBudget = 20 * time.Second
	byocRefusalTTL  = 30 * time.Second
	stoppingRetries = 5
)

// ownedRoom is a persistent room that reports its own permanent fence.
type ownedRoom interface {
	persistentRoom
	Fenced() <-chan struct{}
	TerminalCause() error
}

// byocRoomFactory prepares a room under a request-bounded setup context; the
// room itself lives until lifetime ends or it is closed.
type byocRoomFactory func(setup, lifetime context.Context) (ownedRoom, error)

type byocAttachment struct {
	room       ownedRoom
	state      *bridgeState
	operations sync.WaitGroup
	stop       chan struct{}
	watchDone  chan struct{}
	done       chan struct{}
	err        error // immutable after done
	reported   bool  // owner.mu
}

type byocOwner struct {
	ctx      context.Context
	cancel   context.CancelFunc
	subject  string
	factory  byocRoomFactory
	enroll   func(context.Context, string) (localroom.JoinResult, error)
	stopping func(error) bool
	backoff  func(int) time.Duration
	gate     chan struct{} // serializes setup and join, never effects
	pins     *connectorchat.PinOwner
	onPin    func(connectorchat.PinnedMember, bool) error

	mu           sync.Mutex
	closed       bool
	active       *byocAttachment
	retired      []*byocAttachment
	refusal      error
	refusalUntil time.Time
	activity     string
	presentation instructionPresentation
	operations   sync.WaitGroup
	drainOnce    sync.Once
	drained      chan struct{}
}

func newBYOCOwner(parent context.Context, subject string, factory byocRoomFactory, enroll func(context.Context, string) (localroom.JoinResult, error)) *byocOwner {
	ctx, cancel := context.WithCancel(parent)
	pins, _ := connectorchat.NewPinOwner(connectorchat.PinnedMemberFromContext(parent))
	return &byocOwner{ctx: ctx, cancel: cancel, subject: subject, factory: factory, enroll: enroll,
		pins:     pins,
		stopping: func(err error) bool { return localroom.APIErrorCode(err) == "server_stopping" },
		backoff:  func(attempt int) time.Duration { return time.Duration(100<<attempt) * time.Millisecond },
		gate:     make(chan struct{}, 1), activity: "unknown", drained: make(chan struct{})}
}

func byocProfile() connectorchat.Profile {
	return connectorchat.Profile{AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
		DisplayPrefix: "OpenCode", Description: "OpenCode persistent project-plugin conversation"}
}

func byocOptions(subject, expectedRoomID string) localroom.Options {
	return localroom.Options{Profile: byocProfile(), ExpectedRoomID: expectedRoomID, Subject: subject,
		NativeSupport: connectorchat.NativeSupport{Queue: true, Steer: true, Interrupt: true},
		InitialStatus: localroom.AgentStatus{Status: "unknown"}}
}

// newBYOCRoom ties setup cancellation to the room only while it is being
// built. A room completed after its setup expired is closed, never installed.
func newBYOCRoom(setup, lifetime context.Context, subject, expectedRoomID string) (ownedRoom, error) {
	roomCtx, cancel := context.WithCancel(lifetime)
	stop := context.AfterFunc(setup, cancel)
	options := byocOptions(subject, expectedRoomID)
	// The setup's intent (a passive startup lookup or a use) governs the
	// first attachment only; the room's lifetime stays the owner's.
	options.PassiveStartup = connectorchat.IsPassive(setup)
	room, err := localroom.New(roomCtx, options)
	setupEnded := !stop()
	if err != nil {
		cancel()
		return nil, err
	}
	if setupEnded {
		closeCtx, cancelClose := context.WithTimeout(context.Background(), bridgeRequestTimeout)
		closeErr := room.Close(closeCtx)
		cancelClose()
		cancel()
		return nil, errors.Join(errors.New("OpenCode attachment setup ended before it completed"), closeErr)
	}
	return &cancelOnClose{Room: room, cancel: cancel}, nil
}

type cancelOnClose struct {
	*localroom.Room
	cancel context.CancelFunc
}

func (room *cancelOnClose) Close(ctx context.Context) error {
	defer room.cancel()
	return room.Room.Close(ctx)
}

func isEnrollmentRefusal(err error) bool {
	return errors.Is(err, localroom.ErrNotEnrolled) || errors.Is(err, localroom.ErrMemberDismissed) || errors.Is(err, localroom.ErrManagedOwned)
}

func joinHint(err error) error {
	switch {
	case errors.Is(err, localroom.ErrNotEnrolled):
		return fmt.Errorf("this OpenCode conversation has not joined Teamup; call the teamup join tool with a new idempotency_key: %w", err)
	case errors.Is(err, localroom.ErrMemberDismissed):
		return fmt.Errorf("%s: %w", connectorchat.DismissedMembershipHint, err)
	case errors.Is(err, localroom.ErrManagedOwned):
		return fmt.Errorf("this conversation is under managed control; BYOC cannot attach it: %w", err)
	default:
		return err
	}
}

func (o *byocOwner) admit(parent context.Context) (context.Context, func(), error) {
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return nil, nil, errors.New("OpenCode bridge is closed")
	}
	o.operations.Add(1)
	o.mu.Unlock()
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(o.ctx, cancel)
	return ctx, func() { stop(); cancel(); o.operations.Done() }, nil
}

// startProbeInterval paces the startup wait; tests shorten it.
var startProbeInterval = localroom.DormantProbeInterval

// start attaches passively at startup and never starts the server. While the
// room is down it keeps waiting, admitted like any operation so Close waits
// for it; a refusal (which only an explicit join changes) ends the wait.
func (o *byocOwner) start() {
	ctx, done, err := o.admit(o.ctx)
	if err != nil {
		return
	}
	go func() {
		defer done()
		_ = connectorchat.AttachWhenRunning(ctx, func(ctx context.Context) error {
			a, err := o.borrow(ctx)
			if err == nil {
				a.operations.Done()
			}
			return err
		}, func(err error) bool {
			return isEnrollmentRefusal(err) || errors.Is(err, connectorchat.ErrPinConflict)
		}, startProbeInterval)
	}()
}

func (o *byocOwner) acquire(ctx context.Context) error {
	select {
	case o.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-o.ctx.Done():
		return o.ctx.Err()
	}
}

func (o *byocOwner) borrow(ctx context.Context) (*byocAttachment, error) {
	setup, cancel := context.WithTimeout(ctx, byocSetupBudget)
	defer cancel()
	if err := o.acquire(setup); err != nil {
		return nil, err
	}
	defer func() { <-o.gate }()
	return o.attachLocked(setup)
}

func roomFenced(room ownedRoom) bool {
	select {
	case <-room.Fenced():
		return true
	default:
		return false
	}
}

// prepare builds a room, retrying only a definite server_stopping refusal,
// which wrote nothing. Every attempt shares the one setup budget.
func (o *byocOwner) prepare(setup context.Context) (ownedRoom, error) {
	for attempt := 0; ; attempt++ {
		lifetime := connectorchat.WithPinOwner(o.ctx, o.pins)
		room, err := o.factory(setup, lifetime)
		if err == nil && room != nil {
			value := room.Attachment()
			if value.NativeSubject != o.subject {
				err = errors.New("OpenCode setup returned a mismatched native subject")
			} else {
				err = connectorchat.ObservePinnedAttachment(lifetime, connectorchat.PinnedMember{MemberID: value.MemberID, AuthorityEpoch: value.AuthorityEpoch})
				if err == nil && o.onPin != nil {
					err = o.onPin(connectorchat.PinnedMember{MemberID: value.MemberID, AuthorityEpoch: value.AuthorityEpoch}, false)
				}
			}
			if err != nil {
				closeCtx, cancel := context.WithTimeout(context.Background(), bridgeRequestTimeout)
				err = errors.Join(err, room.Close(closeCtx))
				cancel()
				room = nil
			}
		}
		if err == nil || !o.stopping(err) || attempt == stoppingRetries-1 {
			return room, err
		}
		timer := time.NewTimer(o.backoff(attempt))
		select {
		case <-setup.Done():
			timer.Stop()
			return nil, setup.Err()
		case <-timer.C:
		}
	}
}

// attachLocked runs with the setup gate held and never holds mu across setup.
// A returned attachment carries one operation reference for the caller.
func (o *byocOwner) attachLocked(setup context.Context) (*byocAttachment, error) {
	o.mu.Lock()
	if o.closed || setup.Err() != nil || o.ctx.Err() != nil {
		o.mu.Unlock()
		return nil, errors.New("OpenCode bridge attachment was cancelled")
	}
	if a := o.active; a != nil {
		if !roomFenced(a.room) {
			a.operations.Add(1)
			o.mu.Unlock()
			return a, nil
		}
		o.retireLocked(a)
	}
	if o.refusal != nil && (o.refusalUntil.IsZero() || time.Now().Before(o.refusalUntil)) {
		err := o.refusal
		o.mu.Unlock()
		return nil, err
	}
	o.mu.Unlock()
	room, err := o.prepare(setup)
	if err != nil {
		o.mu.Lock()
		if !o.closed && (isEnrollmentRefusal(err) || errors.Is(err, connectorchat.ErrPinConflict)) {
			o.refusal, o.refusalUntil = joinHint(err), time.Now().Add(byocRefusalTTL)
			if errors.Is(err, localroom.ErrMemberDismissed) || errors.Is(err, connectorchat.ErrPinConflict) {
				o.refusalUntil = time.Time{}
			}
		}
		o.mu.Unlock()
		return nil, joinHint(err)
	}
	a := &byocAttachment{room: room, state: newBridgeState(), stop: make(chan struct{}), watchDone: make(chan struct{}), done: make(chan struct{})}
	o.mu.Lock()
	if o.closed || setup.Err() != nil || o.ctx.Err() != nil || room.Attachment().NativeSubject != o.subject || roomFenced(room) {
		failure := errors.New("OpenCode setup returned a cancelled, mismatched or fenced attachment")
		if cause := room.TerminalCause(); cause != nil {
			failure = joinHint(cause)
		}
		close(a.watchDone)
		close(a.stop)
		o.retired = append(o.retired, a)
		go o.finishRetirement(a)
		o.mu.Unlock()
		return nil, failure
	}
	a.state.activity = o.activity
	o.active, o.refusal = a, nil
	o.presentation.capture(room)
	a.operations.Add(1)
	go func() {
		defer close(a.watchDone)
		select {
		case <-a.stop:
		case <-room.Fenced():
			o.mu.Lock()
			o.retireLocked(a)
			o.mu.Unlock()
		}
	}()
	o.mu.Unlock()
	return a, nil
}

// retireLocked detaches a only if it is still current. The room is fenced and
// closed by the retirement; its unsettled native call keeps gating delivery.
func (o *byocOwner) retireLocked(a *byocAttachment) {
	if o.active != a {
		return
	}
	o.active = nil
	o.presentation.capture(a.room)
	if cause := a.room.TerminalCause(); cause != nil {
		o.refusal, o.refusalUntil = joinHint(cause), time.Now().Add(byocRefusalTTL)
		if errors.Is(cause, localroom.ErrMemberDismissed) {
			o.refusalUntil = time.Time{}
		}
	}
	close(a.stop)
	o.retired = append(o.retired, a)
	go o.finishRetirement(a)
}

// finishRetirement fences and closes the room before anything else. An
// unsettled native call's proof is not written afterwards: closing the
// session makes core resolve its executing input as unknown.
func (o *byocOwner) finishRetirement(a *byocAttachment) {
	a.err = a.room.Close(context.Background())
	a.operations.Wait()
	<-a.watchDone
	close(a.done)
}

// nativeReadyLocked: every retired attachment has completed its retirement
// (admitted operations drained, watcher stopped, room fenced and closed; a
// cleanup failure stays reported but does not gate), and none still has a
// native call that began and was not reported finished. Finish arriving is
// settlement: the plugin's delivery loop is serial and awaits the prompt.
func (o *byocOwner) nativeReadyLocked() bool {
	for _, a := range o.retired {
		select {
		case <-a.done:
		default:
			return false
		}
		if a.state.nativePending() {
			return false
		}
	}
	return true
}

func (o *byocOwner) join(ctx context.Context, payload json.RawMessage) (map[string]any, error) {
	var input connectorchat.JoinRequest
	if err := decodePayload(payload, &input); err != nil {
		return nil, err
	}
	if err := connectorchat.ValidateJoinKey(input.IdempotencyKey); err != nil {
		return nil, err
	}
	if _, err := connectorchat.VerifySuppliedSubject(o.subject, input.SessionID); err != nil {
		return nil, err
	}
	setup, cancel := context.WithTimeout(ctx, byocSetupBudget)
	defer cancel()
	if err := o.acquire(setup); err != nil {
		return nil, err
	}
	defer func() { <-o.gate }()
	o.mu.Lock()
	closed := o.closed
	o.mu.Unlock()
	if closed {
		return nil, errors.New("OpenCode bridge is closed")
	}
	joined, err := o.enroll(setup, input.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	value := map[string]any{"outcome": string(joined.Outcome), "member_id": joined.MemberID,
		"authority_epoch": joined.AuthorityEpoch, "enrollment_revision": joined.EnrollmentRevision, "replayed": joined.Replayed}
	switch joined.Outcome {
	case localroom.JoinEnrolled:
	case localroom.JoinDismissed, localroom.JoinRefusedDismissed, localroom.JoinManagedOwned:
		return value, nil
	default:
		return nil, errors.New("unknown Teamup enrollment outcome")
	}
	value["outcome"] = "joined_offline"
	changed, err := o.pins.ApplyJoin(connectorchat.PinnedMember{MemberID: joined.MemberID, AuthorityEpoch: joined.AuthorityEpoch}, joined.Replayed)
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
	if changed {
		if o.active != nil {
			o.retireLocked(o.active)
		}
		o.presentation = instructionPresentation{}
	}
	if !joined.Replayed {
		o.refusal, o.refusalUntil = nil, time.Time{}
	}
	o.mu.Unlock()
	if pin := o.pins.Pin(); pin != nil && o.onPin != nil {
		if err := o.onPin(*pin, !joined.Replayed); err != nil {
			o.cancel()
			return nil, err
		}
	}
	a, err := o.attachLocked(setup)
	if err == nil {
		defer a.operations.Done()
		if got := a.room.Attachment(); got.MemberID != joined.MemberID || got.AuthorityEpoch != joined.AuthorityEpoch {
			err = errors.New("joined OpenCode member does not match its attachment")
			o.mu.Lock()
			o.retireLocked(a)
			o.mu.Unlock()
		}
	}
	if err == nil {
		// A cached attachment proves nothing by itself: check it with core.
		checkCtx, cancelCheck := context.WithTimeout(setup, bridgeRequestTimeout)
		err = a.room.EnsureConnected(checkCtx)
		cancelCheck()
	}
	if err == nil {
		o.mu.Lock()
		ready := !o.closed && o.active == a && !roomFenced(a.room) && o.nativeReadyLocked()
		o.mu.Unlock()
		if ready {
			value["outcome"], value["access"], value["presence_scope"] = "joined_ready", "push", "extension_instance"
		} else {
			err = errors.New("the previous OpenCode native delivery is still finishing")
		}
	}
	if err != nil {
		value["reason"] = err.Error()
	}
	o.presentCleanup(value)
	return value, nil
}

func (o *byocOwner) deliveryClaim(ctx context.Context) (any, error) {
	o.mu.Lock()
	a := o.active
	if a == nil || roomFenced(a.room) || !o.nativeReadyLocked() {
		o.mu.Unlock()
		return map[string]any{"input": nil}, nil
	}
	a.operations.Add(1)
	o.mu.Unlock()
	defer a.operations.Done()
	return a.state.claim(ctx, a.room)
}

func (o *byocOwner) deliveryEffectStarted(payload json.RawMessage) (any, error) {
	var input struct {
		Generation string `json:"generation"`
		InputID    string `json:"input_id"`
	}
	if err := decodePayload(payload, &input); err != nil {
		return nil, err
	}
	// Only the current attachment may begin a native effect, and the check and
	// the mark happen under the same lock retirement takes (no I/O inside).
	o.mu.Lock()
	defer o.mu.Unlock()
	a := o.active
	if a == nil || a.state.generation != input.Generation || roomFenced(a.room) {
		return nil, errors.New("stale OpenCode delivery generation")
	}
	if err := a.state.beginEffect(a.room, input.Generation, input.InputID); err != nil {
		return nil, err
	}
	return map[string]any{"accepted": true}, nil
}

func (o *byocOwner) deliveryFinish(ctx context.Context, payload json.RawMessage) (any, error) {
	var input nativeFinishInput
	if err := decodePayload(payload, &input); err != nil {
		return nil, err
	}
	o.mu.Lock()
	var a *byocAttachment
	current := false
	if o.active != nil && o.active.state.generation == input.Generation {
		a, current = o.active, true
	}
	for _, old := range o.retired {
		if old.state.generation == input.Generation {
			a = old
		}
	}
	o.mu.Unlock()
	if a == nil {
		return nil, errors.New("stale OpenCode delivery generation")
	}
	err := a.state.finish(ctx, a.room, input)
	if err != nil && a.state.settledInput(input.InputID) && (!current || errors.Is(err, errStaleProof)) {
		// The native call settled locally, but its proof belongs to a session
		// that is gone; core resolves that executing input as unknown itself.
		return map[string]any{"recorded": false}, nil
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"recorded": true}, nil
}

func (o *byocOwner) signal(ctx context.Context, payload json.RawMessage) (any, error) {
	var input struct {
		Kind string `json:"kind"`
	}
	if err := decodePayload(payload, &input); err != nil {
		return nil, err
	}
	if input.Kind != "working" && input.Kind != "idle" && input.Kind != "waiting" && input.Kind != "unknown" {
		return nil, errors.New("invalid OpenCode session signal")
	}
	status := localroom.AgentStatus{Status: "unknown"}
	now := time.Now().UTC()
	if input.Kind == "working" {
		status.Status, status.ObservedAt = "busy", &now
	}
	if input.Kind == "idle" {
		status.Status, status.ObservedAt = "idle", &now
	}
	o.mu.Lock()
	o.activity = status.Status
	a := o.active
	if a != nil && !roomFenced(a.room) {
		a.operations.Add(1)
	} else {
		a = nil
	}
	o.mu.Unlock()
	if a == nil {
		return map[string]any{"recorded": false}, nil
	}
	defer a.operations.Done()
	if err := a.room.UpdateStatus(ctx, status); err != nil {
		return nil, err
	}
	a.state.mu.Lock()
	a.state.activity = status.Status
	a.state.mu.Unlock()
	return map[string]any{"recorded": true}, nil
}

const managedOnboardHint = "Teamup project chat is attached through this managed OpenCode session. Recipients and delivery behavior are explicit."

const onboardHint = "Teamup tools are available in this OpenCode session. A conversation joins deliberately: call the teamup join tool with a new idempotency_key. A joined conversation reconnects automatically. Channel instructions accompany the first successful Teamup tool result."

func (o *byocOwner) dispatch(parent context.Context, method string, payload json.RawMessage) (any, error) {
	ctx, done, err := o.admit(parent)
	if err != nil {
		return nil, err
	}
	defer done()
	requestCtx, cancel := context.WithTimeout(ctx, bridgeRequestTimeout)
	defer cancel()
	switch method {
	case "bridge.ping":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "chat_enabled": true}, nil
	case "chat.onboard":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		// Presentation only: never attaches and never consumes instructions.
		o.mu.Lock()
		defer o.mu.Unlock()
		if a := o.active; a != nil && !roomFenced(a.room) {
			return map[string]any{"attached": true, "hint": onboardHint, "attachment": a.room.Attachment()}, nil
		}
		return map[string]any{"attached": false, "hint": onboardHint}, nil
	case "chat.instruction_updates":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		o.mu.Lock()
		defer o.mu.Unlock()
		if a := o.active; a != nil {
			o.presentation.capture(a.room)
		}
		return map[string]any{"changed": o.presentation.takeChanged()}, nil
	case "chat.join":
		return o.join(ctx, payload)
	case "delivery.claim":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		// The plugin's delivery poll and signals are background work.
		return o.deliveryClaim(connectorchat.Passive(requestCtx))
	case "delivery.effect_started":
		return o.deliveryEffectStarted(payload)
	case "delivery.finish":
		return o.deliveryFinish(connectorchat.Passive(requestCtx), payload)
	case "session.signal":
		return o.signal(connectorchat.Passive(requestCtx), payload)
	case "chat.send_budget":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		return o.sendBudget(ctx)
	}
	toolMethod, ok := cutChatMethod(method)
	if !ok || !connectorchat.ValidOneCallMethod(toolMethod) {
		return nil, connectorchat.ErrUnsupportedToolMethod
	}
	if toolMethod == "leave" {
		if err := connectorchat.ValidateLeavePayload(payload); err != nil {
			return nil, err
		}
	}
	a, err := o.borrow(ctx)
	if err != nil {
		return nil, err
	}
	defer a.operations.Done()
	toolCtx := ctx
	if toolMethod != "send" {
		toolCtx = requestCtx
	}
	value, err := connectorchat.ExecuteTool(toolCtx, presentingRoom{a.room}, toolMethod, payload)
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
	o.presentation.capture(a.room)
	if toolMethod == "status" || toolMethod == "read_instructions" {
		// Consume exactly the settings this result shows, and only if the
		// result can actually be delivered.
		if shown, ok := value["instructions"].([]connectorchat.Instruction); ok && fitsBridgePayload(value) {
			o.presentation.consumeShown(shown)
		}
	}
	o.mu.Unlock()
	o.presentInstructions(value)
	o.presentCleanup(value)
	return value, nil
}

func cutChatMethod(method string) (string, bool) {
	const prefix = "chat."
	if len(method) <= len(prefix) || method[:len(prefix)] != prefix {
		return "", false
	}
	return method[len(prefix):], true
}

// sendBudget is the plugin's private, non-consuming lookup of the core send
// wait, used to size the bridge request timeout for a send.
func (o *byocOwner) sendBudget(ctx context.Context) (any, error) {
	a, err := o.borrow(ctx)
	if err != nil {
		return nil, err
	}
	defer a.operations.Done()
	requestCtx, cancel := context.WithTimeout(ctx, bridgeRequestTimeout)
	defer cancel()
	snapshot, err := a.room.Snapshot(requestCtx)
	if err != nil {
		return nil, err
	}
	budget, ok := snapshot["send_wait_timeout_ms"]
	if !ok {
		return nil, errors.New("Teamup send wait timeout is unavailable")
	}
	return map[string]any{"send_wait_timeout_ms": budget}, nil
}

// presentingRoom leaves instruction presentation to the owner, so an
// attachment replacement neither loses nor repeats it.
type presentingRoom struct{ ownedRoom }

func (room presentingRoom) Leave(ctx context.Context, input connectorchat.LeaveInput) (map[string]any, error) {
	return connectorchat.ExecuteLeave(ctx, room.ownedRoom, input)
}

func (room presentingRoom) TakeInstructionUpdates() []connectorchat.Instruction { return nil }
func (room presentingRoom) AcknowledgeInitialInstructions() connectorchat.Attachment {
	return room.Attachment()
}

// presentInstructions adds pending instructions to a successful result only
// when they fit; otherwise they stay pending and the result is unchanged.
func (o *byocOwner) presentInstructions(value map[string]any) {
	o.mu.Lock()
	defer o.mu.Unlock()
	updates := o.presentation.pendingList()
	if len(updates) == 0 {
		return
	}
	value["instruction_updates"] = updates
	if fitsBridgePayload(value) {
		o.presentation.consume(updates)
		return
	}
	delete(value, "instruction_updates")
}

// presentCleanup reports each completed retirement failure once, if it fits.
func (o *byocOwner) presentCleanup(value map[string]any) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var messages []string
	var shown []*byocAttachment
	for _, a := range o.retired {
		select {
		case <-a.done:
			if a.err != nil && !a.reported {
				messages, shown = append(messages, a.err.Error()), append(shown, a)
			}
		default:
		}
	}
	if len(messages) == 0 {
		return
	}
	value["attachment_cleanup"] = messages
	if !fitsBridgePayload(value) {
		delete(value, "attachment_cleanup")
		return
	}
	for _, a := range shown {
		a.reported = true
	}
}

func fitsBridgePayload(value map[string]any) bool {
	encoded, err := json.Marshal(value)
	return err == nil && len(encoded) <= maximumPayloadBytes
}

func (o *byocOwner) Close(ctx context.Context) error {
	o.cancel() // setup cancellation precedes the owner lock
	o.mu.Lock()
	o.closed = true
	if o.active != nil {
		o.retireLocked(o.active)
	}
	o.mu.Unlock()
	o.drainOnce.Do(func() { go func() { o.operations.Wait(); close(o.drained) }() })
	if err := waitOwnerDone(ctx, o.drained); err != nil {
		return err
	}
	o.mu.Lock()
	retired := append([]*byocAttachment(nil), o.retired...)
	o.mu.Unlock()
	var err error
	for _, a := range retired {
		if waitErr := waitOwnerDone(ctx, a.done); waitErr != nil {
			err = errors.Join(err, waitErr)
			continue
		}
		err = errors.Join(err, a.err)
	}
	return err
}

func waitOwnerDone(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	default:
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("OpenCode bridge work did not finish: %w", ctx.Err())
	}
}

// instructionPresentation survives attachment replacement. The first capture
// queues the full current settings; later ones queue changes and removals.
type instructionPresentation struct {
	known   map[string]connectorchat.Instruction
	pending map[string]connectorchat.Instruction
	changed bool
}

func (p *instructionPresentation) capture(room ownedRoom) {
	first := p.known == nil
	if first {
		p.known, p.pending = map[string]connectorchat.Instruction{}, map[string]connectorchat.Instruction{}
	}
	differs := false
	current := map[string]connectorchat.Instruction{}
	for _, value := range room.Attachment().Instructions {
		current[value.ChannelID] = value
	}
	for id, old := range p.known {
		if _, present := current[id]; !present && !old.Removed {
			old.Text, old.Removed = "", true
			p.known[id], p.pending[id] = old, old
			differs = true
		}
	}
	for _, value := range current {
		differs = p.merge(value) || differs
	}
	for _, value := range room.TakeInstructionUpdates() {
		differs = p.merge(value) || differs
	}
	if differs && !first {
		p.changed = true
	}
}

func (p *instructionPresentation) merge(value connectorchat.Instruction) bool {
	old, exists := p.known[value.ChannelID]
	if exists && (value.Revision < old.Revision || old == value) {
		return false
	}
	p.known[value.ChannelID], p.pending[value.ChannelID] = value, value
	return true
}

func (p *instructionPresentation) takeChanged() bool {
	changed := p.changed
	p.changed = false
	return changed
}

func (p *instructionPresentation) pendingList() []connectorchat.Instruction {
	values := make([]connectorchat.Instruction, 0, len(p.pending))
	for _, value := range p.pending {
		values = append(values, value)
	}
	sort.Slice(values, func(i, j int) bool { return values[i].ChannelID < values[j].ChannelID })
	return values
}

// consume clears only the exact updates presented; a newer one stays pending.
func (p *instructionPresentation) consume(shown []connectorchat.Instruction) {
	for _, value := range shown {
		if p.pending[value.ChannelID] == value {
			delete(p.pending, value.ChannelID)
		}
	}
}

// consumeShown clears pending updates represented by a full explicit read.
func (p *instructionPresentation) consumeShown(current []connectorchat.Instruction) {
	present := map[string]connectorchat.Instruction{}
	for _, value := range current {
		present[value.ChannelID] = value
	}
	for id, update := range p.pending {
		value, ok := present[id]
		if (update.Removed && !ok) || (ok && value == update) {
			delete(p.pending, id)
		}
	}
}
