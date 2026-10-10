package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

// One SDK-owned subject per private bridge. The gate serializes setup, not
// effects or native completion. Identity never comes from a request payload.
type bridgeOwner struct {
	mu                  sync.Mutex
	ctx                 context.Context
	cancel              context.CancelFunc
	hello               Hello
	pins                *connectorchat.PinOwner
	onPin               func(connectorchat.PinnedMember, bool) error
	gate                chan struct{}
	closed              bool
	active              *bridgeAttachment
	retired             []*bridgeAttachment
	operations          sync.WaitGroup
	drainOnce           sync.Once
	drained             chan struct{}
	refusal             error
	refusalUntil        time.Time
	currentInstructions []instruction
	pendingInstructions []instruction
	instructionsSeen    bool
	instructionsChanged bool
	factory             func(context.Context, context.Context) (*copilotRoom, error)
	enroll              func(context.Context, string) (localroom.JoinResult, error)
}

type bridgeAttachment struct {
	room       *copilotRoom
	state      *bridgeState
	operations sync.WaitGroup
	stop       chan struct{}
	watchDone  chan struct{}
	done       chan struct{}
	err        error // immutable after done
	reported   bool  // owner.mu
}

// startProbeInterval paces the bridge owner's startup wait; tests shorten it.
var startProbeInterval = localroom.DormantProbeInterval

func newBridgeOwner(parent context.Context, hello Hello) *bridgeOwner {
	ctx, cancel := context.WithCancel(parent)
	pins, _ := connectorchat.NewPinOwner(connectorchat.PinnedMemberFromContext(parent))
	o := &bridgeOwner{ctx: ctx, cancel: cancel, hello: hello, pins: pins, gate: make(chan struct{}, 1), drained: make(chan struct{})}
	o.factory = func(setup, lifetime context.Context) (*copilotRoom, error) {
		return newCopilotRoomWithSetup(lifetime, setup, hello.ProjectRoot, hello.SessionID, hello.ExpectedRoomID)
	}
	o.enroll = func(ctx context.Context, key string) (localroom.JoinResult, error) {
		return localroom.Enroll(ctx, localroom.Options{Profile: copilotBYOCProfile(), Subject: hello.SessionID,
			ExpectedRoomID: hello.ExpectedRoomID, RequestTimeout: roomRequestTimeout}, key)
	}
	return o
}

func (o *bridgeOwner) admit(parent context.Context) (context.Context, func(), error) {
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return nil, nil, errors.New("Copilot bridge is closed")
	}
	o.operations.Add(1)
	o.mu.Unlock()
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(o.ctx, cancel)
	return ctx, func() { stop(); cancel(); o.operations.Done() }, nil
}

// start attaches passively at startup and never starts the server. While the
// room is down it keeps waiting, admitted like any operation so Close waits
// for it; a refusal (which only an explicit join changes) ends the wait.
func (o *bridgeOwner) start() {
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

func (o *bridgeOwner) acquire(ctx context.Context) error {
	select {
	case o.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-o.ctx.Done():
		return o.ctx.Err()
	}
}

func (o *bridgeOwner) borrow(ctx context.Context) (*bridgeAttachment, error) {
	setup, cancel := context.WithTimeout(ctx, bridgeSetupTimeout)
	defer cancel()
	if err := o.acquire(setup); err != nil {
		return nil, err
	}
	defer func() { <-o.gate }()
	return o.attachLocked(setup)
}

// Called with the setup gate, never with mu. Each returned attachment is
// admitted as an operation before a watcher may retire it.
func (o *bridgeOwner) attachLocked(ctx context.Context) (*bridgeAttachment, error) {
	o.mu.Lock()
	if o.closed || ctx.Err() != nil || o.ctx.Err() != nil {
		o.mu.Unlock()
		return nil, errors.New("Copilot bridge attachment was cancelled")
	}
	if a := o.active; a != nil {
		if err := a.room.closedErr(); err == nil {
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
	lifetime := connectorchat.WithPinOwner(o.ctx, o.pins)
	room, err := o.factory(ctx, lifetime)
	if err == nil && room != nil {
		value := room.Attachment()
		if value.NativeSubject != o.hello.SessionID {
			err = errors.New("Copilot setup returned a mismatched native subject")
		} else {
			err = connectorchat.ObservePinnedAttachment(lifetime, connectorchat.PinnedMember{MemberID: value.MemberID, AuthorityEpoch: value.AuthorityEpoch})
			if err == nil && o.onPin != nil {
				err = o.onPin(connectorchat.PinnedMember{MemberID: value.MemberID, AuthorityEpoch: value.AuthorityEpoch}, false)
			}
		}
	}
	if err != nil {
		if room != nil {
			err = errors.Join(err, room.Close(context.Background()))
		}
		o.mu.Lock()
		if !o.closed && (isEnrollmentRefusal(err) || errors.Is(err, connectorchat.ErrPinConflict)) {
			o.refusal = copilotEnrollmentHint(err)
			o.refusalUntil = time.Now().Add(30 * time.Second)
			if errors.Is(err, localroom.ErrMemberDismissed) || errors.Is(err, connectorchat.ErrPinConflict) {
				o.refusalUntil = time.Time{}
			}
		}
		o.mu.Unlock()
		return nil, copilotEnrollmentHint(err)
	}
	if room == nil {
		return nil, errors.New("Copilot factory returned no attachment")
	}
	a := &bridgeAttachment{room: room, state: newBridgeState(), stop: make(chan struct{}), watchDone: make(chan struct{}), done: make(chan struct{})}
	o.mu.Lock()
	value := room.Attachment()
	invalid := o.closed || ctx.Err() != nil || o.ctx.Err() != nil || value.NativeSubject != o.hello.SessionID || room.closedErr() != nil
	if invalid {
		failure := errors.Join(errors.New("Copilot setup returned an invalid or detached attachment"), room.closedErr())
		if !o.closed && value.NativeSubject == o.hello.SessionID && isEnrollmentRefusal(failure) {
			o.refusal = copilotEnrollmentHint(failure)
			o.refusalUntil = time.Now().Add(30 * time.Second)
		}
		close(a.watchDone)
		o.retired = append(o.retired, a)
		close(a.stop)
		go o.finishRetirement(a)
		o.mu.Unlock()
		return nil, copilotEnrollmentHint(failure)
	}
	o.active = a
	o.refusal = nil
	o.syncInstructionsLocked(value.Instructions)
	a.operations.Add(1)
	go func() {
		defer close(a.watchDone)
		select {
		case <-a.stop:
		case <-room.Fenced():
			o.mu.Lock()
			if o.active == a {
				o.retireLocked(a)
			}
			o.mu.Unlock()
		}
	}()
	o.mu.Unlock()
	return a, nil
}

func isEnrollmentRefusal(err error) bool {
	return errors.Is(err, localroom.ErrNotEnrolled) || errors.Is(err, localroom.ErrMemberDismissed) || errors.Is(err, localroom.ErrManagedOwned)
}

func (o *bridgeOwner) retireLocked(a *bridgeAttachment) {
	if o.active != a {
		return
	}
	o.syncInstructionsLocked(a.room.Attachment().Instructions)
	o.active = nil
	a.room.markFenced(nil)
	if cause := a.room.TerminalCause(); cause != nil {
		o.refusal = copilotEnrollmentHint(cause)
		o.refusalUntil = time.Now().Add(30 * time.Second)
		if errors.Is(cause, localroom.ErrMemberDismissed) {
			o.refusalUntil = time.Time{}
		}
	}
	close(a.stop)
	o.retired = append(o.retired, a)
	go o.finishRetirement(a)
}

func (o *bridgeOwner) finishRetirement(a *bridgeAttachment) {
	o.mu.Lock()
	shutdown := o.closed
	o.mu.Unlock()
	if shutdown {
		// This retirement is the sole settlement owner. Close waits on done
		// within its own context; it must never block on a synchronous Once
		// behind someone else's network request.
		a.state.settle(a.room)
	}
	a.err = a.room.Close(context.Background())
	a.operations.Wait()
	<-a.watchDone
	close(a.done)
}

func (o *bridgeOwner) join(ctx context.Context, payload json.RawMessage) (any, error) {
	var input connectorchat.JoinRequest
	if err := DecodePayload(payload, &input); err != nil {
		return nil, err
	}
	if err := connectorchat.ValidateJoinKey(input.IdempotencyKey); err != nil {
		return nil, err
	}
	if _, err := connectorchat.VerifySuppliedSubject(o.hello.SessionID, input.SessionID); err != nil {
		return nil, err
	}
	setup, cancel := context.WithTimeout(ctx, bridgeSetupTimeout)
	defer cancel()
	if err := o.acquire(setup); err != nil {
		return nil, err
	}
	defer func() { <-o.gate }()
	o.mu.Lock()
	closed := o.closed
	o.mu.Unlock()
	if closed || setup.Err() != nil {
		return nil, errors.New("Copilot bridge is closed")
	}
	joined, err := o.enroll(setup, input.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	value := map[string]any{"outcome": string(joined.Outcome), "member_id": joined.MemberID, "authority_epoch": joined.AuthorityEpoch, "enrollment_revision": joined.EnrollmentRevision, "replayed": joined.Replayed}
	if joined.Outcome != localroom.JoinEnrolled {
		return value, nil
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
		o.currentInstructions, o.pendingInstructions = nil, nil
		o.instructionsSeen, o.instructionsChanged = false, false
	}
	if !joined.Replayed {
		o.refusal = nil
		o.refusalUntil = time.Time{}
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
			err = errors.New("joined Copilot member does not match its attachment")
			o.mu.Lock()
			o.retireLocked(a)
			o.mu.Unlock()
		} else {
			err = a.room.refreshContext(setup)
		}
	}
	if err == nil {
		o.mu.Lock()
		ready := !o.closed && o.active == a && a.room.closedErr() == nil && o.nativeReadyLocked()
		o.mu.Unlock()
		if ready {
			value["outcome"] = "joined_ready"
			value["access"] = "push"
			value["presence_scope"] = "extension_instance"
		} else {
			err = errors.New("previous Copilot native delivery or attachment is still stopping")
		}
	}
	if err != nil {
		value["reason"] = err.Error()
	}
	return value, nil
}

// Native completion is independent of core proof/room cleanup. A validated
// finish settles the old invocation even if its revoked handle cannot record.
func (o *bridgeOwner) nativeReadyLocked() bool {
	if a := o.active; a != nil {
		a.state.mu.Lock()
		oldPending := a.state.effectStarted && !a.state.locallySettled && a.state.active != nil && a.state.active.Session != a.room.currentSession().generation
		a.state.mu.Unlock()
		if oldPending {
			return false
		}
	}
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

func (o *bridgeOwner) delivery(ctx context.Context, method string, payload json.RawMessage) (any, error) {
	if method == "delivery.claim" {
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
	}
	if method == "delivery.finish" {
		var input nativeFinishInput
		if err := DecodePayload(payload, &input); err != nil {
			return nil, err
		}
		o.mu.Lock()
		var a *bridgeAttachment
		if o.active != nil && o.active.state.generation == input.Generation {
			a = o.active
		}
		for _, old := range o.retired {
			if old.state.generation == input.Generation {
				a = old
				break
			}
		}
		o.mu.Unlock()
		if a == nil {
			return nil, errors.New("stale Copilot delivery generation")
		}
		if err := a.state.finish(ctx, a.room, input); err != nil {
			return nil, err
		}
		return map[string]any{"recorded": true}, nil
	}
	o.mu.Lock()
	a := o.active
	if a == nil || a.room.closedErr() != nil || !o.nativeReadyLocked() {
		o.mu.Unlock()
		if method == "delivery.claim" {
			return map[string]any{"input": nil}, nil
		}
		return nil, errors.New("Copilot attachment is not ready for native input")
	}
	a.operations.Add(1)
	o.mu.Unlock()
	defer a.operations.Done()
	return dispatchBridgeOperation(ctx, a.room, a.state, method, payload)
}

func (o *bridgeOwner) dispatch(parent context.Context, method string, payload json.RawMessage) (any, error) {
	ctx, done, err := o.admit(parent)
	if err != nil {
		return nil, err
	}
	defer done()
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
		return map[string]any{"hint": "Teamup tools are available. Call teamup_join with an idempotency_key to enroll this conversation; existing enrollment reattaches automatically. Channel instructions accompany the first successful ordinary result."}, nil
	case "chat.join":
		value, err := o.join(ctx, payload)
		if err == nil {
			o.decorate(value, false)
		}
		return value, err
	case "delivery.claim", "delivery.effect_started", "delivery.finish":
		return o.delivery(ctx, method, payload)
	case "chat.instruction_updates":
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		o.mu.Lock()
		if o.active != nil {
			o.syncInstructionsLocked(o.active.room.Attachment().Instructions)
		}
		changed := o.instructionsChanged
		o.instructionsChanged = false
		o.mu.Unlock()
		return map[string]any{"changed": changed}, nil
	case "session.signal":
		var input struct {
			Kind      string `json:"kind"`
			ErrorType string `json:"error_type,omitempty"`
		}
		if err := DecodePayload(payload, &input); err != nil {
			return nil, err
		}
		// Validation precedes any attachment access; validation does not connect.
		if err := validateCopilotSignal(input.Kind, input.ErrorType); err != nil {
			return nil, err
		}
		o.mu.Lock()
		a := o.active
		if a != nil && a.room.closedErr() == nil {
			a.operations.Add(1)
		} else {
			a = nil
		}
		o.mu.Unlock()
		if a == nil {
			return map[string]any{"recorded": false}, nil
		}
		defer a.operations.Done()
		return dispatchBridgeOperation(ctx, a.room, a.state, method, payload)
	}
	switch method {
	case "chat.status", "chat.instructions", "chat.snapshot", "chat.history", "chat.inbox", "chat.send_budget", "chat.send", "chat.acknowledge", "chat.leave":
	default:
		return nil, connectorchat.ErrUnsupportedToolMethod
	}
	if method == "chat.leave" {
		if err := connectorchat.ValidateLeavePayload(payload); err != nil {
			return nil, err
		}
	}
	a, err := o.borrow(ctx)
	if err != nil {
		return nil, err
	}
	defer a.operations.Done()
	if err := a.room.closedErr(); err != nil {
		return nil, copilotEnrollmentHint(err)
	}
	if method == "chat.instructions" {
		if err := requireEmptyPayload(payload); err != nil {
			return nil, err
		}
		value, err := a.room.refreshAndAttachment(ctx)
		if err != nil {
			return nil, err
		}
		result := modelAttachment(value)
		if err := checkBridgeResponseSize(result); err != nil {
			return nil, err
		}
		o.mu.Lock()
		// A concurrent event or replacement may be newer than this response.
		// Never overwrite its cache with the captured older settings, and clear
		// only updates actually represented by the successful explicit read.
		if o.active == a {
			o.syncInstructionsLocked(a.room.Attachment().Instructions)
		}
		o.consumePresentedLocked(value.Instructions)
		o.mu.Unlock()
		return result, nil
	}
	value, err := dispatchBridgeOperation(ctx, a.room, a.state, method, payload)
	if err == nil {
		o.mu.Lock()
		if o.active == a {
			o.syncInstructionsLocked(a.room.Attachment().Instructions)
		}
		o.mu.Unlock()
		if method != "chat.send_budget" {
			o.decorate(value, true)
		}
	}
	return value, err
}

func validateCopilotSignal(kind, errorType string) error {
	if (kind == "working" || kind == "idle") && errorType == "" {
		return nil
	}
	if kind == "error" {
		switch errorType {
		case "authentication", "authorization", "quota", "rate_limit":
			return nil
		}
	}
	return errors.New("unsupported Copilot native signal")
}

func (o *bridgeOwner) syncInstructionsLocked(current []instruction) {
	previous := map[string]instruction{}
	present := map[string]bool{}
	for _, v := range o.currentInstructions {
		previous[v.ChannelID] = v
	}
	queue := func(v instruction) {
		for i, p := range o.pendingInstructions {
			if p.ChannelID == v.ChannelID {
				o.pendingInstructions[i] = v
				return
			}
		}
		o.pendingInstructions = append(o.pendingInstructions, v)
	}
	for _, v := range current {
		present[v.ChannelID] = true
		if old, ok := previous[v.ChannelID]; !ok || old != v {
			queue(v)
			if o.instructionsSeen {
				o.instructionsChanged = true
			}
		}
	}
	for _, v := range o.currentInstructions {
		if !present[v.ChannelID] {
			queue(instruction{ChannelID: v.ChannelID, Removed: true})
			o.instructionsChanged = true
		}
	}
	o.currentInstructions = append([]instruction(nil), current...)
	o.instructionsSeen = true
}

func (o *bridgeOwner) consumePresentedLocked(shown []instruction) {
	byChannel := make(map[string]instruction, len(shown))
	for _, v := range shown {
		byChannel[v.ChannelID] = v
	}
	kept := o.pendingInstructions[:0]
	for _, update := range o.pendingInstructions {
		v, present := byChannel[update.ChannelID]
		if (update.Removed && !present) || (present && v == update) {
			continue
		}
		kept = append(kept, update)
	}
	o.pendingInstructions = kept
}

func (o *bridgeOwner) decorate(result any, instructions bool) {
	value, ok := result.(map[string]any)
	if !ok {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if instructions && len(o.pendingInstructions) > 0 {
		value["instruction_updates"] = append([]instruction(nil), o.pendingInstructions...)
		if checkBridgeResponseSize(value) == nil {
			o.pendingInstructions = nil
		} else {
			delete(value, "instruction_updates")
		}
	}
	var cleanup []string
	var presented []*bridgeAttachment
	for _, a := range o.retired {
		select {
		case <-a.done:
			if a.err != nil && !a.reported {
				cleanup = append(cleanup, a.err.Error())
				presented = append(presented, a)
			}
		default:
		}
	}
	if len(cleanup) > 0 {
		value["attachment_cleanup"] = cleanup
		if checkBridgeResponseSize(value) != nil {
			delete(value, "attachment_cleanup")
		} else {
			for _, a := range presented {
				a.reported = true
			}
		}
	}
}

func (o *bridgeOwner) Close(ctx context.Context) error {
	o.cancel() // setup cancellation before any owner lock
	o.mu.Lock()
	o.closed = true
	if o.active != nil {
		o.retireLocked(o.active)
	}
	o.mu.Unlock()
	o.drainOnce.Do(func() { go func() { o.operations.Wait(); close(o.drained) }() })
	if err := waitBridgeDone(ctx, o.drained); err != nil {
		return err
	}
	o.mu.Lock()
	retired := append([]*bridgeAttachment(nil), o.retired...)
	o.mu.Unlock()
	var err error
	for _, a := range retired {
		if e := waitBridgeDone(ctx, a.done); e != nil {
			err = errors.Join(err, e)
		} else {
			err = errors.Join(err, a.err)
		}
	}
	return err
}

func waitBridgeDone(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	default:
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("Copilot bridge owners did not drain: %w", ctx.Err())
	}
}
