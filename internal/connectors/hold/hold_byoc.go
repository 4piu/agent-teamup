package hold

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

// C3: the BYOC branch of the shared hold child (Amp and Pi plugins). It
// reports ready before any core session, joins only explicitly, reattaches an
// enrolled conversation once at startup, and keeps every native delivery
// addressed to the one conversation the child was started for.

const (
	holdSetupBudget  = 20 * time.Second
	holdRefusalTTL   = 30 * time.Second
	holdStopRetries  = 5
	holdCloseTimeout = 10 * time.Second
)

type holdRoom interface {
	CurrentRoomInstructions() *connectorchat.RoomInstructions
	PendingRoomInstructions() *connectorchat.PresentedRoomInstructions
	ConsumePresentedRoomInstructions(*connectorchat.PresentedRoomInstructions) bool
	ReadRoomInstructions(context.Context) (*connectorchat.PresentedRoomInstructions, error)
	connectorchat.ToolRoom
	connectorchat.RenderedToolRoom
	managedWakeStore
	EnsureConnected(context.Context) error
	Fenced() <-chan struct{}
	TerminalCause() error
}

type holdFactory func(setup, lifetime context.Context) (holdRoom, error)

type holdAttachment struct {
	room        holdRoom
	ctx         context.Context // pump lifetime
	cancel      context.CancelFunc
	retired     bool // owner.mu
	pumpStarted bool // owner.mu
	pump        *managedWakePump
	pumpDone    chan struct{}
	operations  sync.WaitGroup
	stop        chan struct{}
	watchDone   chan struct{}
	done        chan struct{}
	err         error // immutable after done
	reported    bool  // owner.mu
}

type holdOwner struct {
	ctx         context.Context
	cancel      context.CancelFunc
	subject     string
	factory     holdFactory
	enroll      func(context.Context, string) (localroom.JoinResult, error)
	stopping    func(error) bool
	backoff     func(int) time.Duration
	stream      *managedStream
	methods     map[string]ManagedMethod
	displayName string
	push        bool // the plugin has a native wake route
	gate        chan struct{}
	pins        *connectorchat.PinOwner
	onPin       func(connectorchat.PinnedMember, bool) error

	mu              sync.Mutex
	closed          bool
	active          *holdAttachment
	retired         []*holdAttachment
	refusal         error
	refusalUntil    time.Time
	deliveryEnabled bool
	activity        *managedFrame
	presentation    holdPresentation
	operations      sync.WaitGroup
	drainOnce       sync.Once
	drained         chan struct{}
}

func newHoldOwner(parent context.Context, subject string, factory holdFactory, enroll func(context.Context, string) (localroom.JoinResult, error), stream *managedStream, methods map[string]ManagedMethod, displayName string, push bool) *holdOwner {
	ctx, cancel := context.WithCancel(parent)
	pins, _ := connectorchat.NewPinOwner(connectorchat.PinnedMemberFromContext(parent))
	return &holdOwner{ctx: ctx, cancel: cancel, subject: subject, factory: factory, enroll: enroll,
		pins:     pins,
		stopping: func(err error) bool { return localroom.APIErrorCode(err) == "server_stopping" },
		backoff:  func(attempt int) time.Duration { return time.Duration(100<<attempt) * time.Millisecond },
		stream:   stream, methods: methods, displayName: displayName, push: push,
		gate: make(chan struct{}, 1), drained: make(chan struct{})}
}

// newBYOCHoldRoom ties setup cancellation to the room only while it is built;
// a room completed after its setup ended is closed, never installed.
func newBYOCHoldRoom(setup, lifetime context.Context, options localroom.Options) (holdRoom, error) {
	roomCtx, cancel := context.WithCancel(lifetime)
	stop := context.AfterFunc(setup, cancel)
	// The setup's intent governs the first attachment only.
	room, err := localroom.New(roomCtx, options)
	setupEnded := !stop()
	if err != nil {
		cancel()
		return nil, err
	}
	if setupEnded {
		closeCtx, cancelClose := context.WithTimeout(context.Background(), holdCloseTimeout)
		closeErr := room.Close(closeCtx)
		cancelClose()
		cancel()
		return nil, errors.Join(errors.New("Teamup attachment setup ended before it completed"), closeErr)
	}
	return &holdRoomCloser{Room: room, cancel: cancel}, nil
}

type holdRoomCloser struct {
	*localroom.Room
	cancel context.CancelFunc
}

func (room *holdRoomCloser) Close(ctx context.Context) error {
	defer room.cancel()
	return room.Room.Close(ctx)
}

func holdJoinHint(err error) error {
	switch {
	case errors.Is(err, localroom.ErrNotEnrolled):
		return fmt.Errorf("this conversation has not joined Teamup; call teamup_join with a new idempotency_key: %w", err)
	case errors.Is(err, localroom.ErrMemberDismissed):
		return fmt.Errorf("%s: %w", connectorchat.DismissedMembershipHint, err)
	case errors.Is(err, localroom.ErrManagedOwned):
		return fmt.Errorf("this conversation is under managed control; BYOC cannot attach it: %w", err)
	default:
		return err
	}
}

func holdRefusal(err error) bool {
	return errors.Is(err, localroom.ErrNotEnrolled) || errors.Is(err, localroom.ErrMemberDismissed) || errors.Is(err, localroom.ErrManagedOwned)
}

func holdFenced(room holdRoom) bool {
	select {
	case <-room.Fenced():
		return true
	default:
		return false
	}
}

func (o *holdOwner) admit(parent context.Context) (context.Context, func(), error) {
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return nil, nil, errors.New("Teamup connector is closed")
	}
	o.operations.Add(1)
	o.mu.Unlock()
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(o.ctx, cancel)
	return ctx, func() { stop(); cancel(); o.operations.Done() }, nil
}

// startProbeInterval paces the owners' startup wait; tests shorten it.
var startProbeInterval = localroom.DormantProbeInterval

// start attaches passively at startup and never starts the server. While the
// room is down it keeps waiting, admitted like any operation so Close waits
// for it; a refusal (which only an explicit join changes) ends the wait.
func (o *holdOwner) start() {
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
			return holdRefusal(err) || errors.Is(err, connectorchat.ErrPinConflict)
		}, startProbeInterval)
	}()
}

func (o *holdOwner) acquire(ctx context.Context) error {
	select {
	case o.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-o.ctx.Done():
		return o.ctx.Err()
	}
}

func (o *holdOwner) borrow(ctx context.Context) (*holdAttachment, error) {
	setup, cancel := context.WithTimeout(ctx, holdSetupBudget)
	defer cancel()
	if err := o.acquire(setup); err != nil {
		return nil, err
	}
	defer func() { <-o.gate }()
	return o.attachLocked(setup)
}

func (o *holdOwner) prepare(setup context.Context) (holdRoom, error) {
	for attempt := 0; ; attempt++ {
		lifetime := connectorchat.WithPinOwner(o.ctx, o.pins)
		room, err := o.factory(setup, lifetime)
		if err == nil && room != nil {
			value := room.Attachment()
			if value.NativeSubject != o.subject {
				err = errors.New("Teamup setup returned a mismatched native subject")
			} else {
				err = connectorchat.ObservePinnedAttachment(lifetime, connectorchat.PinnedMember{MemberID: value.MemberID, AuthorityEpoch: value.AuthorityEpoch})
				if err == nil && o.onPin != nil {
					err = o.onPin(connectorchat.PinnedMember{MemberID: value.MemberID, AuthorityEpoch: value.AuthorityEpoch}, false)
				}
			}
			if err != nil {
				closeCtx, cancel := context.WithTimeout(context.Background(), holdCloseTimeout)
				err = errors.Join(err, room.Close(closeCtx))
				cancel()
				room = nil
			}
		}
		if err == nil || !o.stopping(err) || attempt == holdStopRetries-1 {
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

// attachLocked runs with the setup gate held, never holding mu across setup.
// A returned attachment carries one operation reference for the caller.
func (o *holdOwner) attachLocked(setup context.Context) (*holdAttachment, error) {
	o.mu.Lock()
	if o.closed || setup.Err() != nil || o.ctx.Err() != nil {
		o.mu.Unlock()
		return nil, errors.New("Teamup attachment was cancelled")
	}
	if a := o.active; a != nil {
		if !holdFenced(a.room) {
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
		if !o.closed && (holdRefusal(err) || errors.Is(err, connectorchat.ErrPinConflict)) {
			o.refusal, o.refusalUntil = holdJoinHint(err), time.Now().Add(holdRefusalTTL)
			if errors.Is(err, localroom.ErrMemberDismissed) || errors.Is(err, connectorchat.ErrPinConflict) {
				o.refusalUntil = time.Time{}
			}
		}
		o.mu.Unlock()
		return nil, holdJoinHint(err)
	}
	ctx, cancel := context.WithCancel(o.ctx)
	a := &holdAttachment{room: room, ctx: ctx, cancel: cancel, pumpDone: make(chan struct{}),
		stop: make(chan struct{}), watchDone: make(chan struct{}), done: make(chan struct{})}
	o.mu.Lock()
	if o.closed || setup.Err() != nil || o.ctx.Err() != nil || room.Attachment().NativeSubject != o.subject || room.Attachment().MemberID == "" || holdFenced(room) {
		failure := errors.New("Teamup setup returned a cancelled, mismatched or fenced attachment")
		if cause := room.TerminalCause(); cause != nil {
			failure = holdJoinHint(cause)
		}
		close(a.watchDone)
		a.retired = true
		close(a.stop)
		o.retired = append(o.retired, a)
		go o.finishRetirement(a)
		o.mu.Unlock()
		return nil, failure
	}
	o.active, o.refusal = a, nil
	o.presentation.capture(room)
	a.operations.Add(1)
	o.startPumpLocked(a)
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

// startPumpLocked starts native wake-ups for the current attachment only when
// the plugin enabled them and has a native wake route.
func (o *holdOwner) startPumpLocked(a *holdAttachment) {
	if !o.push || !o.deliveryEnabled || a.retired || a.pumpStarted || o.active != a || !o.retirementsDoneLocked() {
		return
	}
	a.pumpStarted = true
	activity := ""
	if o.activity != nil {
		activity = o.activity.Status
	}
	pump := newManagedWakePump(a.room, o.stream, o.methods, o.displayName, activity)
	a.pump = pump
	// Register delivery under owner.mu, before retirement can close and drain
	// the room. Only the pump's lifetime wait runs asynchronously.
	if !pump.start() {
		close(a.pumpDone)
		return
	}
	go func() {
		defer close(a.pumpDone)
		<-a.ctx.Done()
	}()
}

// retirementsDoneLocked: every retired attachment has stopped its pump,
// closed its room and drained its operations. A new pump starts only then; a
// completed cleanup failure is reported, not gating.
func (o *holdOwner) retirementsDoneLocked() bool {
	for _, a := range o.retired {
		select {
		case <-a.done:
		default:
			return false
		}
	}
	return true
}

func (o *holdOwner) retireLocked(a *holdAttachment) {
	if o.active != a {
		return
	}
	o.active = nil
	a.retired = true
	o.presentation.capture(a.room)
	if cause := a.room.TerminalCause(); cause != nil {
		o.refusal, o.refusalUntil = holdJoinHint(cause), time.Now().Add(holdRefusalTTL)
		if errors.Is(cause, localroom.ErrMemberDismissed) {
			o.refusalUntil = time.Time{}
		}
	}
	close(a.stop)
	o.retired = append(o.retired, a)
	go o.finishRetirement(a)
}

// finishRetirement fences and closes the room before waiting for anything;
// an outstanding native call stays on the stream until its receipt.
func (o *holdOwner) finishRetirement(a *holdAttachment) {
	a.cancel()
	a.err = a.room.Close(context.Background())
	o.mu.Lock()
	started := a.pumpStarted
	if !started {
		a.pumpStarted = true // a late start can never run now
	}
	o.mu.Unlock()
	if !started {
		close(a.pumpDone)
	}
	<-a.pumpDone
	a.operations.Wait()
	<-a.watchDone
	close(a.done)
	o.mu.Lock()
	if o.active != nil {
		o.startPumpLocked(o.active)
	}
	o.mu.Unlock()
}

func (o *holdOwner) enableDelivery() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.deliveryEnabled = true
	if o.active != nil {
		o.startPumpLocked(o.active)
	}
}

func (o *holdOwner) observeStatus(ctx context.Context, frame managedFrame) error {
	o.mu.Lock()
	copied := frame
	o.activity = &copied
	a := o.active
	var pump *managedWakePump
	if a != nil && !holdFenced(a.room) {
		a.operations.Add(1)
		pump = a.pump
	} else {
		a = nil
	}
	o.mu.Unlock()
	if a == nil {
		return nil
	}
	defer a.operations.Done()
	if pump != nil {
		// The running pump routes by activity and retries a waiting
		// wake-up when the activity changes.
		return pump.observeStatus(ctx, frame)
	}
	status := localroom.AgentStatus{Status: frame.Status, ObservedAt: frame.ObservedAt}
	if frame.Code != "" || frame.Summary != "" {
		status.Reason = &connectorchat.Reason{Code: frame.Code, Summary: frame.Summary}
	}
	return a.room.UpdateStatus(ctx, status)
}

func (o *holdOwner) join(ctx context.Context, raw json.RawMessage) (map[string]any, error) {
	var input connectorchat.JoinRequest
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return nil, fmt.Errorf("invalid join input: %w", err)
	}
	if err := connectorchat.ValidateJoinKey(input.IdempotencyKey); err != nil {
		return nil, err
	}
	if _, err := connectorchat.VerifySuppliedSubject(o.subject, input.SessionID); err != nil {
		return nil, err
	}
	setup, cancel := context.WithTimeout(ctx, holdSetupBudget)
	defer cancel()
	if err := o.acquire(setup); err != nil {
		return nil, err
	}
	defer func() { <-o.gate }()
	o.mu.Lock()
	closed := o.closed
	o.mu.Unlock()
	if closed {
		return nil, errors.New("Teamup connector is closed")
	}
	joined, err := o.enroll(setup, input.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	value := map[string]any{"outcome": string(joined.Outcome), "member_id": joined.MemberID,
		"authority_epoch": joined.AuthorityEpoch, "enrollment_revision": joined.EnrollmentRevision, "replayed": joined.Replayed,
		"room_instructions": joined.RoomInstructions}
	switch joined.Outcome {
	case localroom.JoinEnrolled:
		if joined.RoomInstructions != nil && joined.RoomInstructions.Revision > 0 {
			value["guidance"] = holdRoomMemoryGuidance
		}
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
		o.presentation = holdPresentation{}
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
			err = errors.New("joined member does not match its attachment")
			o.mu.Lock()
			o.retireLocked(a)
			o.mu.Unlock()
		}
	}
	if err == nil {
		// A cached attachment proves nothing by itself: check it with core.
		checkCtx, cancelCheck := context.WithTimeout(setup, holdCloseTimeout)
		err = a.room.EnsureConnected(checkCtx)
		cancelCheck()
	}
	if err == nil {
		o.mu.Lock()
		switch {
		case o.closed || o.active != a || holdFenced(a.room):
			err = errors.New("the attachment was retired while joining")
		case o.push && (!o.retirementsDoneLocked() || o.stream.busy()):
			// Same result as OpenCode and Copilot: enrolled, but push is not
			// ready until the previous native delivery has finished.
			err = errors.New("the previous native delivery is still finishing")
		}
		o.mu.Unlock()
	}
	if err == nil {
		access := "pull_only"
		if o.push {
			access = "push"
		}
		value["outcome"], value["access"], value["presence_scope"] = "joined_ready", access, "extension_instance"
	} else {
		value["reason"] = err.Error()
	}
	o.presentCleanup(value)
	return value, nil
}

// holdPresentingRoom leaves instruction presentation to the owner, so a room
// replacement neither loses nor repeats it.
type holdPresentingRoom struct{ holdRoom }

func (room holdPresentingRoom) Leave(ctx context.Context, input connectorchat.LeaveInput) (map[string]any, error) {
	return connectorchat.ExecuteLeave(ctx, room.holdRoom, input)
}

func (room holdPresentingRoom) TakeInstructionUpdates() []connectorchat.Instruction { return nil }
func (room holdPresentingRoom) AcknowledgeInitialInstructions() connectorchat.Attachment {
	return room.Attachment()
}

func (o *holdOwner) tool(parent context.Context, method string, raw json.RawMessage) (map[string]any, error) {
	ctx, done, err := o.admit(parent)
	if err != nil {
		return nil, err
	}
	defer done()
	if method == "join" {
		return o.join(ctx, raw)
	}
	admin := connectorchat.RoomAdminTool(method)
	if !connectorchat.ValidOneCallMethod(method) && !admin {
		return nil, connectorchat.ErrUnsupportedToolMethod
	}
	if admin {
		if _, err := connectorchat.EncodeRoomAdmin(method, raw); err != nil {
			return nil, err
		}
	}
	if method == "leave" {
		if err := connectorchat.ValidateLeavePayload(raw); err != nil {
			return nil, err
		}
	}
	a, err := o.borrow(ctx)
	if err != nil {
		return nil, err
	}
	defer a.operations.Done()
	ctx, _ = connectorchat.BindOperationSettings(ctx, a.room)
	var value map[string]any
	if method == "status" {
		value, err = statusResult(ctx, a.room, raw)
	} else if admin {
		adminRoom, ok := a.room.(connectorchat.RoomAdminRoom)
		if !ok {
			return nil, connectorchat.ErrUnsupportedToolMethod
		}
		value, err = connectorchat.ExecuteRoomAdmin(ctx, adminRoom, method, raw)
	} else {
		value, err = connectorchat.ExecuteTool(ctx, holdPresentingRoom{a.room}, method, raw)
	}
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
	o.presentation.capture(a.room)
	o.mu.Unlock()
	o.presentCleanup(value)
	return value, nil
}

// toolResult runs a structured tool and presents its whole receipt as text,
// with pending instruction changes where they fit; exactly those it presented
// stop being pending. Join includes its required policy in the whole receipt.
func (o *holdOwner) toolResult(ctx context.Context, id uint64, method string, raw json.RawMessage, envelope *resultEnvelope) (json.RawMessage, error) {
	size, err := resultSizer(id, envelope)
	if err != nil {
		return nil, err
	}
	presentation, err := basePresentation(ctx, size)
	if err != nil {
		return nil, err
	}
	var served *connectorchat.OperationSettings
	if method != "join" {
		ctx, served = connectorchat.WithOperationSettings(ctx)
	}
	value, err := o.tool(ctx, method, raw)
	if err != nil {
		return nil, err
	}
	if served != nil {
		if _, settingsErr := served.Settings(); settingsErr == nil {
			presentation.ResolveSettings = served.Settings
		}
	}
	result, err := receiptResult(value, presentation)
	if err != nil {
		return nil, err
	}
	if method == "join" {
		// Join's required full policy is already in the whole receipt; unlike
		// optional context it must not be withheld by the ordinary page budget.
		encoded, err := encodeHoldJSON(result.rendered.Text)
		if err == nil {
			o.mu.Lock()
			if policy, ok := value["room_instructions"].(*connectorchat.RoomInstructions); ok && policy != nil {
				if selected := o.presentation.pendingRoomPolicy; selected != nil && selected.Instructions.Equal(*policy) {
					o.presentation.consumeRoomPolicy(selected.Clone())
				}
			}
			o.mu.Unlock()
		}
		return encoded, err
	}
	return o.present(result)
}

// present decorates a result with the pending instruction changes that fit
// and consumes exactly those. Selection and consumption share one critical
// section (decoration is pure measurement), so concurrent results never
// present the same change twice.
func (o *holdOwner) present(result holdResult) (json.RawMessage, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.presentation.policyErr != nil {
		return nil, o.presentation.policyErr
	}
	var err error
	result, err = result.withRoomPolicy(o.presentation.pendingRoomPolicy)
	if err != nil {
		return nil, err
	}
	// The notice belongs to the current attachment's session.
	var noticeRoom any
	if o.active != nil && !o.active.retired {
		noticeRoom = o.active.room
	}
	if !result.rendered.RoomPolicyRead {
		if result.rendered, err = connectorchat.DecorateBuildNotice(result.rendered, noticeRoom, result.presentation); err != nil {
			return nil, err
		}
	}
	encoded, shown, err := result.decorate(o.presentation.pendingList())
	if err != nil {
		return nil, err
	}
	o.presentation.consumePresented(shown)
	o.presentation.consumeRoomPolicy(result.rendered.PresentedRoomInstructions)
	connectorchat.ConsumePresentedBuildNotice(noticeRoom, result.rendered.PresentedBuildNotice)
	return encoded, nil
}

// mailboxTool runs a mailbox entry tool on the current attachment. Invalid
// input is refused before attaching.
func (o *holdOwner) mailboxTool(parent context.Context, id uint64, method string, raw json.RawMessage, envelope *resultEnvelope) (json.RawMessage, error) {
	if err := connectorchat.ValidateRenderedTool(method, raw); err != nil {
		return nil, err
	}
	size, err := resultSizer(id, envelope)
	if err != nil {
		return nil, err
	}
	ctx, done, err := o.admit(parent)
	if err != nil {
		return nil, err
	}
	defer done()
	a, err := o.borrow(ctx)
	if err != nil {
		return nil, err
	}
	defer a.operations.Done()
	result, err := executeMailboxTool(ctx, a.room, size, method, raw)
	if err != nil {
		return nil, err
	}
	if shown := result.rendered.PresentedRoomInstructions; shown != nil {
		shown.SourceIdentity = a.room
	}
	o.mu.Lock()
	o.presentation.capture(a.room)
	o.mu.Unlock()
	encoded, err := o.present(result)
	if err == nil {
		connectorchat.ReportMailboxSeen(ctx, a.room, result.rendered)
	}
	return encoded, err
}

func holdFits(value map[string]any) bool {
	encoded, err := json.Marshal(value)
	return err == nil && len(encoded) <= connectorchat.MaximumToolInputBytes
}

func (o *holdOwner) presentCleanup(value map[string]any) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var messages []string
	var shown []*holdAttachment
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
	if !holdFits(value) {
		delete(value, "attachment_cleanup")
		return
	}
	for _, a := range shown {
		a.reported = true
	}
}

func (o *holdOwner) Close(ctx context.Context) error {
	o.cancel() // setup cancellation precedes the owner lock
	o.mu.Lock()
	o.closed = true
	if o.active != nil {
		o.retireLocked(o.active)
	}
	o.mu.Unlock()
	o.drainOnce.Do(func() { go func() { o.operations.Wait(); close(o.drained) }() })
	if err := holdWait(ctx, o.drained); err != nil {
		return err
	}
	o.mu.Lock()
	retired := append([]*holdAttachment(nil), o.retired...)
	o.mu.Unlock()
	var err error
	for _, a := range retired {
		if waitErr := holdWait(ctx, a.done); waitErr != nil {
			err = errors.Join(err, waitErr)
			continue
		}
		err = errors.Join(err, a.err)
	}
	return err
}

func holdWait(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	default:
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("Teamup connector work did not finish: %w", ctx.Err())
	}
}

func runBYOCHoldSubject(ctx context.Context, input io.Reader, output io.Writer, subject string, profile connectorchat.Profile, support connectorchat.NativeSupport, methods map[string]ManagedMethod, expectedRoomID string, push bool) error {
	reader, hello, err := readHoldHello(ctx, input, subject)
	if err != nil {
		return err
	}
	pins, err := connectorchat.NewPinOwner(hello.PinnedMember)
	if err != nil {
		return err
	}
	ctx = connectorchat.WithPinOwner(ctx, pins)
	options := localroom.Options{Profile: profile, ExpectedRoomID: expectedRoomID, Subject: subject, NativeSupport: support,
		InitialStatus: localroom.AgentStatus{Status: "unknown"}}
	if !push {
		// Pull-only: advertise no native route this connector will not use.
		options.NativeSupport = connectorchat.NativeSupport{}
	}
	kinds := map[string]string{}
	for _, method := range methods {
		kinds[method.MethodID] = method.ResponseKind
	}
	stream := &managedStream{pending: make(map[uint64]chan managedFrame), retained: make(map[uint64]string), kinds: kinds}
	owner := newHoldOwner(ctx, subject, func(setup, lifetime context.Context) (holdRoom, error) {
		return newBYOCHoldRoom(setup, lifetime, options)
	}, func(ctx context.Context, key string) (localroom.JoinResult, error) {
		return localroom.Enroll(ctx, options, key)
	}, stream, methods, profile.DisplayPrefix, push)
	owner.onPin = func(pin connectorchat.PinnedMember, fresh bool) error {
		return stream.write(managedFrame{Kind: "membership", ChildGeneration: hello.ChildGeneration, PinnedMember: &pin, FreshJoin: fresh})
	}
	return runBYOCHold(ctx, reader, output, subject, owner)
}

// The host, not a replaceable hold child, owns the membership incarnation.
// Read exactly one bounded hello before starting any room lookup or effect.
type holdHello struct {
	Kind            string                      `json:"kind"`
	NativeSubject   string                      `json:"native_subject"`
	ChildGeneration uint64                      `json:"child_generation"`
	PinnedMember    *connectorchat.PinnedMember `json:"pinned_member,omitempty"`
}

func readHoldHello(ctx context.Context, input io.Reader, subject string) (*bufio.Reader, holdHello, error) {
	stop := func() bool { return true }
	if closer, ok := input.(io.Closer); ok {
		stop = context.AfterFunc(ctx, func() { _ = closer.Close() })
	}
	defer stop()
	reader := bufio.NewReaderSize(input, 4096)
	line, err := reader.ReadSlice('\n')
	if err != nil {
		return nil, holdHello{}, fmt.Errorf("read Teamup hold hello: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	var hello holdHello
	if err := decoder.Decode(&hello); err != nil {
		return nil, hello, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, hello, errors.New("invalid Teamup hold hello trailing data")
	}
	if hello.Kind != "hello" || hello.NativeSubject != subject || hello.ChildGeneration == 0 || hello.ChildGeneration > 9007199254740991 {
		return nil, hello, errors.New("invalid Teamup hold host identity or generation")
	}
	if hello.PinnedMember != nil {
		if err := hello.PinnedMember.Validate(); err != nil {
			return nil, hello, err
		}
	}
	return reader, hello, nil
}

// runBYOCHold serves the hold stream for a user-started conversation.
// holdShutdownTimeout bounds the whole BYOC hold shutdown.
var holdShutdownTimeout = holdCloseTimeout

func runBYOCHold(parent context.Context, input io.Reader, output io.Writer, subject string, owner *holdOwner) (resultErr error) {
	ctx, cancelRequests := context.WithCancel(parent)
	encoder := json.NewEncoder(output)
	encoder.SetEscapeHTML(false)
	owner.stream.encode = func(frame managedFrame) error { return encoder.Encode(frame) }
	var tools sync.WaitGroup
	// One bounded shutdown owns cancellation, fencing and drain; a request
	// still running past the bound is reported, not waited for.
	defer func() {
		cancelRequests()
		closeCtx, cancel := context.WithTimeout(context.Background(), holdShutdownTimeout)
		defer cancel()
		err := owner.Close(closeCtx)
		finished := make(chan struct{})
		go func() { tools.Wait(); close(finished) }()
		select {
		case <-finished: // completion first: a spent budget is no failure here
		default:
			select {
			case <-finished:
			case <-closeCtx.Done():
				err = errors.Join(err, fmt.Errorf("Teamup hold requests did not finish: %w", closeCtx.Err()))
			}
		}
		resultErr = errors.Join(resultErr, err)
	}()
	// Ready means the private stream works; there is no member until join.
	if err := owner.stream.write(managedFrame{Kind: "ready", NativeSubject: subject}); err != nil {
		return err
	}
	owner.start()
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 32<<10), connectorchat.MaximumToolInputBytes+(64<<10))
	for scanner.Scan() {
		var frame managedFrame
		if json.Unmarshal(scanner.Bytes(), &frame) != nil {
			return errors.New("invalid Teamup hold frame")
		}
		switch frame.Kind {
		case "delivery_enable":
			if frame.ID != 0 {
				return errors.New("invalid Teamup delivery enablement")
			}
			owner.enableDelivery()
		case "native_status":
			if err := owner.observeStatus(ctx, frame); err != nil {
				return err
			}
		case "tool_request":
			if frame.ID == 0 || len(frame.Input) == 0 {
				return errors.New("invalid Teamup tool request")
			}
			tools.Add(1)
			go func(frame managedFrame) {
				defer tools.Done()
				reply := managedFrame{Kind: "tool_response", ID: frame.ID}
				var err error
				if connectorchat.RenderedToolMethod(frame.Method) {
					reply.Result, err = owner.mailboxTool(ctx, frame.ID, frame.Method, frame.Input, frame.ResultEnvelope)
				} else {
					reply.Result, err = owner.toolResult(ctx, frame.ID, frame.Method, frame.Input, frame.ResultEnvelope)
				}
				if err != nil {
					reply.Result = nil
					reply.Error = strings.TrimSpace(err.Error())
					if reply.Error == "" || len(reply.Error) > 512 {
						reply.Error = "Teamup connector tool failed"
					}
				}
				_ = owner.stream.write(reply)
			}(frame)
		case "delivery_response":
			if frame.ID == 0 || (frame.Outcome != "succeeded" && frame.Outcome != "failed" && frame.Outcome != "outcome_unknown") || !owner.stream.resolve(frame) {
				return errors.New("invalid Teamup delivery response")
			}
		default:
			return errors.New("invalid Teamup hold frame")
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return io.EOF
}

// holdPresentation survives attachment replacement: the first capture queues
// the full settings; later captures queue changes and removals.
type holdPresentation struct {
	knownRoomPolicy   *connectorchat.RoomInstructions
	pendingRoomPolicy *connectorchat.PresentedRoomInstructions
	policyErr         error
	known             map[string]connectorchat.Instruction
	pending           map[string]connectorchat.Instruction
}

func (p *holdPresentation) capture(room holdRoom) {
	pending := room.PendingRoomInstructions()
	if pending != nil {
		pending.SourceIdentity = room
	}
	p.captureRoomPolicy(room.CurrentRoomInstructions(), pending)
	if p.known == nil {
		p.known, p.pending = map[string]connectorchat.Instruction{}, map[string]connectorchat.Instruction{}
	}
	current := map[string]connectorchat.Instruction{}
	for _, value := range room.Attachment().Instructions {
		current[value.ChannelID] = value
	}
	for id, old := range p.known {
		if _, present := current[id]; !present && !old.Removed {
			old.Text, old.Removed = "", true
			p.known[id], p.pending[id] = old, old
		}
	}
	merge := func(value connectorchat.Instruction) {
		if old, exists := p.known[value.ChannelID]; exists && (value.Revision < old.Revision || old == value) {
			return
		}
		p.known[value.ChannelID], p.pending[value.ChannelID] = value, value
	}
	for _, value := range current {
		merge(value)
	}
	for _, value := range room.TakeInstructionUpdates() {
		merge(value)
	}
}

func (p *holdPresentation) pendingList() []connectorchat.Instruction {
	values := make([]connectorchat.Instruction, 0, len(p.pending))
	for _, value := range p.pending {
		values = append(values, value)
	}
	sort.Slice(values, func(i, j int) bool { return values[i].ChannelID < values[j].ChannelID })
	return values
}

// consumePresented removes pending updates that a partial read actually
// presented: the same channel and removal state at the same revision and
// text, or a newer revision. Channels the read did not show stay pending.
func (p *holdPresentation) consumePresented(shown []connectorchat.Instruction) {
	for _, value := range shown {
		pending, ok := p.pending[value.ChannelID]
		if !ok || pending.Removed != value.Removed || value.Revision < pending.Revision ||
			value.Revision == pending.Revision && value.Text != pending.Text {
			continue
		}
		delete(p.pending, value.ChannelID)
	}
}
