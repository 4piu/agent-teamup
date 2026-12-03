package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/settings"
)

// C3: a BYOC bridge reports ready before any core session, joins explicitly,
// and reattaches an enrolled conversation once at startup. The bridge serves
// one plugin-verified session for its whole life; its landings are addressed
// to that session, so attachment replacement never reroutes them.

const (
	byocSetupBudget = 20 * time.Second
	byocRefusalTTL  = 30 * time.Second
	stoppingRetries = 5
)

// ownedRoom is a persistent room that reports its own permanent fence.
type ownedRoom interface {
	connectorchat.OwnMemberReader
	persistentRoom
	StartDelivery(localroom.DeliveryPort) error
	Fenced() <-chan struct{}
	TerminalCause() error
}

// byocRoomFactory prepares a room under a request-bounded setup context; the
// room itself lives until lifetime ends or it is closed.
type byocRoomFactory func(setup, lifetime context.Context) (ownedRoom, error)

type byocAttachment struct {
	room       ownedRoom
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
	onLand   func(mailLandEvent) error
	// lastActivity is the latest prompt, tool call, execution event or
	// hand-over, as UnixNano; the idle bridge stops by it (R-4).
	lastActivity atomic.Int64
	// idleBoundOverride replaces the idle bound in tests, as nanoseconds.
	idleBoundOverride atomic.Int64
	// firstAttach is closed when the startup attach has made its first
	// attempt; chat.onboard waits for it so a previously joined session is
	// reported attached (nil until start runs).
	firstAttach     chan struct{}
	firstAttachOnce sync.Once
	port            *ownLandPort
	// projectRoot is the hello's verified root; it selects the settings
	// that bound every model-facing result.
	projectRoot string

	mu           sync.Mutex
	closed       bool
	nativeBusy   bool
	nativeKnown  bool
	active       *byocAttachment
	retired      []*byocAttachment
	refusal      error
	refusalUntil time.Time
	presentation *toolPresentation
	operations   sync.WaitGroup
	drainOnce    sync.Once
	drained      chan struct{}
}

func newBYOCOwner(parent context.Context, subject string, factory byocRoomFactory, enroll func(context.Context, string) (localroom.JoinResult, error)) *byocOwner {
	ctx, cancel := context.WithCancel(parent)
	pins, _ := connectorchat.NewPinOwner(connectorchat.PinnedMemberFromContext(parent))
	o := &byocOwner{ctx: ctx, cancel: cancel, subject: subject, factory: factory, enroll: enroll,
		pins:     pins,
		stopping: func(err error) bool { return localroom.APIErrorCode(err) == "server_stopping" },
		backoff:  func(attempt int) time.Duration { return time.Duration(100<<attempt) * time.Millisecond },
		gate:     make(chan struct{}, 1), drained: make(chan struct{})}
	o.port = &ownLandPort{owner: o, routeID: localroom.NewRouteID("opencode-bridge")}
	o.presentation = &toolPresentation{receipt: o.presentCleanup, byoc: true}
	return o
}

func byocProfile() connectorchat.Profile {
	return connectorchat.Profile{AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
		DisplayPrefix: "OpenCode", Description: ""}
}

func byocOptions(subject, expectedRoomID string) localroom.Options {
	return localroom.Options{Profile: byocProfile(), ExpectedRoomID: expectedRoomID, Subject: subject,
		NativeSupport: connectorchat.NativeSupport{Queue: true, Steer: true},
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
	o.firstAttach = make(chan struct{})
	go func() {
		defer done()
		_ = connectorchat.AttachWhenRunning(ctx, func(ctx context.Context) error {
			a, err := o.borrow(ctx)
			o.firstAttachOnce.Do(func() { close(o.firstAttach) })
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
				if err == nil {
					err = room.StartDelivery(o.port)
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
	a := &byocAttachment{room: room, stop: make(chan struct{}), watchDone: make(chan struct{}), done: make(chan struct{})}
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
	o.active, o.refusal = a, nil
	o.nativeBusy, o.nativeKnown = false, false
	o.presentation.mu.Lock()
	o.presentation.active = room
	o.presentation.instructionPresentation.capture(room)
	o.presentation.mu.Unlock()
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

// retireLocked detaches a only if it is still current. The retirement closes
// the room, which ends its delivery actor.
func (o *byocOwner) retireLocked(a *byocAttachment) {
	if o.active != a {
		return
	}
	o.active = nil
	o.presentation.mu.Lock()
	o.presentation.instructionPresentation.capture(a.room)
	o.presentation.active = nil
	o.presentation.mu.Unlock()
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

// finishRetirement fences and closes the room before anything else, then
// waits for its delivery actor and admitted operations to stop.
func (o *byocOwner) finishRetirement(a *byocAttachment) {
	a.err = a.room.Close(context.Background())
	a.operations.Wait()
	<-a.watchDone
	close(a.done)
}

// nativeReadyLocked: every retired attachment has completed its retirement
// (delivery stopped, admitted operations drained, watcher stopped, room
// fenced and closed; a cleanup failure stays reported but does not gate).
func (o *byocOwner) nativeReadyLocked() bool {
	for _, a := range o.retired {
		select {
		case <-a.done:
		default:
			return false
		}
	}
	return true
}

func (o *byocOwner) join(ctx context.Context, payload json.RawMessage) (map[string]any, error) {
	if err := connectorchat.ValidateToolInput("join", payload); err != nil {
		return nil, err
	}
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
	policy := joined.RoomInstructions
	if joined.Outcome != localroom.JoinEnrolled {
		policy = nil
	}
	if err := joinRoomPolicy(value, policy); err != nil {
		return nil, err
	}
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
		o.presentation.mu.Lock()
		o.presentation.instructionPresentation = instructionPresentation{}
		o.presentation.mu.Unlock()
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
			err = errors.New("the previous OpenCode attachment is still stopping")
		}
	}
	if err != nil {
		value["reason"] = err.Error()
	}
	o.presentCleanup(value)
	return value, nil
}

func (o *byocOwner) signal(ctx context.Context, payload json.RawMessage) (any, error) {
	status, observation, err := decodeSignal(o.subject, time.Now().UTC(), payload)
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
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
	o.mu.Lock()
	if o.active == a {
		o.nativeBusy = status.Status == "busy"
		o.nativeKnown = status.Status == "busy" || status.Status == "idle"
	}
	o.mu.Unlock()

	if observer, ok := a.room.(interface {
		ObserveLimitDelivery(context.Context, localroom.LimitObservation)
	}); ok &&
		(observation.Succeeded || observation.PersonStarted || observation.Source != "") {
		observer.ObserveLimitDelivery(ctx, observation)
	}
	if err := a.room.UpdateStatus(ctx, status); err != nil {
		return nil, err
	}
	return map[string]any{"recorded": true}, nil
}

// runtime publishes the plugin's read of the exact native session through
// the already-active, unfenced attachment only. It never calls borrow, so
// telemetry never attaches a room; without one it records nothing.
func (o *byocOwner) runtime(ctx context.Context, payload json.RawMessage) (any, error) {
	patch, err := decodeRuntime(payload)
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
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
	if !patch.Empty() {
		if err := a.room.UpdateRuntime(ctx, patch); err != nil {
			return nil, err
		}
	}
	return map[string]any{"recorded": true}, nil
}

const mailboxHint = " Recipients are explicit. Channel instructions accompany the first successful Teamup tool result. A short Teamup unread summary announces new mail; read the inbox for new messages."

// managedOnboardHint also tells a managed worker how to reach the user:
// questions go to the room's human member as Teamup messages, never through a
// native question tool that nobody in the room would see.
const managedOnboardHint = "Teamup project chat is attached through this managed OpenCode session." + mailboxHint + " When you need a decision or information from the user, send a Teamup message to the room's human member and end your turn; do not use your harness's built-in ask-the-user tool."

const onboardHint = "Teamup tools are available in this OpenCode session. A conversation joins deliberately: call the teamup join tool with a new idempotency_key. A joined conversation reconnects automatically." + mailboxHint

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
		// Identity only: instructions accompany the first tool result.
		if o.firstAttach != nil {
			select {
			case <-o.firstAttach:
			case <-requestCtx.Done():
			}
		}
		o.mu.Lock()
		defer o.mu.Unlock()
		if a := o.active; a != nil && !roomFenced(a.room) {
			attachment := a.room.Attachment()
			return map[string]any{"attached": true, "hint": onboardHint, "attachment": map[string]any{
				"member_id": attachment.MemberID, "authority_epoch": attachment.AuthorityEpoch}}, nil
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
		value, err := o.join(ctx, payload)
		if err != nil {
			return nil, err
		}
		o.mu.Lock()
		defer o.mu.Unlock()
		if err := presentBridgeOutput(ctx, value); err != nil {
			return nil, err
		}
		o.presentation.mu.Lock()
		defer o.presentation.mu.Unlock()
		if policy, ok := value["room_instructions"].(*connectorchat.RoomInstructions); ok && policy != nil && o.active != nil {
			if err := o.presentation.roomPolicy.capture(o.active.room); err != nil {
				return nil, err
			}
			if selected := o.presentation.roomPolicy.pending; selected != nil && selected.Instructions.Equal(*policy) {
				o.presentation.roomPolicy.consume(o.active.room, selected)
			}
		}
		return value, nil
	case "session.signal":
		// The plugin's signals are background work.
		return o.signal(connectorchat.Passive(requestCtx), payload)
	case "session.runtime":
		return o.runtime(connectorchat.Passive(requestCtx), payload)
	}
	tool, ok := cutChatMethod(method)
	if !ok {
		return nil, connectorchat.ErrUnsupportedToolMethod
	}
	// Invalid input never attaches.
	if err := validateModelTool(tool, payload); err != nil {
		return nil, err
	}
	a, err := o.borrow(ctx)
	if err != nil {
		return nil, err
	}
	defer a.operations.Done()
	o.mu.Lock()
	state := o.presentation
	o.mu.Unlock()
	return runPresentedTool(requestCtx, a.room, o.projectRoot, state, tool, payload)
}

func cutChatMethod(method string) (string, bool) {
	const prefix = "chat."
	if len(method) <= len(prefix) || method[:len(prefix)] != prefix {
		return "", false
	}
	return method[len(prefix):], true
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
	roomPolicy roomPolicyPresentation
	known      map[string]connectorchat.Instruction
	pending    map[string]connectorchat.Instruction
	changed    bool
}

func (p *instructionPresentation) capture(room persistentRoom) {
	// Capturing is non-draining, so an attachment replacement cannot lose a
	// withheld room policy. Errors are returned at the output boundary.
	_ = p.roomPolicy.capture(room)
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

// consumePresented removes pending updates that a result actually
// presented: the same channel and removal state at the same revision and
// text, or a newer revision. Channels it did not show stay pending.
func (p *instructionPresentation) consumePresented(shown []connectorchat.Instruction) {
	for _, value := range shown {
		pending, ok := p.pending[value.ChannelID]
		if !ok || pending.Removed != value.Removed || value.Revision < pending.Revision ||
			value.Revision == pending.Revision && value.Text != pending.Text {
			continue
		}
		delete(p.pending, value.ChannelID)
	}
}

// touch records activity on the bridge.
func (o *byocOwner) touch() { o.lastActivity.Store(time.Now().UnixNano()) }

// idleBound is how long a bridge may go without activity: the member's
// low_delay_ms, never shorter than the fetch interval; the default low delay
// applies while no room is attached or low delay is off (connector.md §4.2).
func (o *byocOwner) idleBound() time.Duration {
	if override := time.Duration(o.idleBoundOverride.Load()); override > 0 {
		return override
	}
	bound := settings.Defaults().LowDelayMS
	var fetch int64 = settings.Defaults().FetchIntervalMS
	o.mu.Lock()
	var room ownedRoom
	if o.active != nil {
		room = o.active.room
	}
	o.mu.Unlock()
	if source, ok := room.(interface {
		PresentationSettings(context.Context) (settings.Settings, error)
	}); ok {
		if current, err := source.PresentationSettings(connectorchat.Passive(o.ctx)); err == nil {
			fetch = current.FetchIntervalMS
			if current.LowDelayMS >= 0 {
				bound = current.LowDelayMS
			}
		}
	}
	return time.Duration(max(bound, fetch)) * time.Millisecond
}

// idleRecheck is how often the idle bound is read again: the member's settings
// reach the bridge after it starts, so a bound read at start can be far off.
const idleRecheck = time.Second

// watchIdle calls stop once the bridge has had no activity for the idle bound
// and no batch is in flight (R-4). The plugin then starts a new bridge at the
// session's next prompt or tool call.
func (o *byocOwner) watchIdle(ctx context.Context, stop func()) {
	o.touch()
	for {
		wait := time.Until(time.Unix(0, o.lastActivity.Load()).Add(o.idleBound()))
		if wait <= 0 {
			o.port.mu.Lock()
			inFlight := o.port.pending != nil
			o.port.mu.Unlock()
			if !inFlight {
				stop()
				return
			}
			wait = time.Second
		}
		wait = min(wait, idleRecheck)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
