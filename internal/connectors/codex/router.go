package codex

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Only BYOC uses this router. Selection is a delivery policy: the latest
// verified enrolled caller, not UI focus or evidence that another thread ended.
// The native queue receives content-free hints, never message content.
type pushRoom interface {
	chatRoom
	mailboxRoom
	startPush() error
	Fenced() <-chan struct{}
	TerminalCause() error
}

type preparedRoomFactory func(setup, lifetime context.Context, subject string) (pushRoom, error)
type codexEnrollFunc func(context.Context, string, string) (localroom.JoinResult, error)

type byocRouter struct {
	ctx          context.Context
	cancel       context.CancelFunc
	validate     subjectValidator
	factory      preparedRoomFactory
	enroll       codexEnrollFunc
	mu           sync.Mutex
	closed       bool
	slots        map[string]*threadSlot
	active       *threadAttachment
	generation   uint64
	nextCall     uint64
	selectedCall uint64 // admission order, never supplied by the client
	retirements  []*codexRetirement
	promotion    *codexPromotion
	promotions   []*codexPromotion
	handoffWait  time.Duration
	selection    chan struct{} // serializes selection; never router.mu across waits
	operations   sync.WaitGroup
	settings     func(context.Context) (settings.Settings, error)
	drainOnce    sync.Once
	drainDone    chan struct{}
}

type threadSlot struct {
	subject string
	gate    chan struct{}
	cache   instructionCache
	pins    *connectorchat.PinOwner
	refusal error // router.mu; permanent for the pinned incarnation
	// holds counts the calls, retirements and promotions that use the slot;
	// lastUsed orders idle slots for eviction. Both are router.mu state.
	holds    int
	lastUsed uint64
}

// codexIdleThreads is how many idle threads keep their state (connector.md
// §4.1, R-5); the least recently used idle thread beyond it is dropped.
const codexIdleThreads = 256

type threadAttachment struct {
	slot       *threadSlot
	room       pushRoom
	ctx        context.Context
	cancel     context.CancelFunc
	generation uint64
	retired    bool // router.mu protects ownership and operation admission
	transient  bool // operation-owned pull-only room; never starts a pump
	operations sync.WaitGroup
	watchDone  chan struct{}
}

type codexRetirement struct {
	done     chan struct{}
	err      error // immutable after done
	reported bool  // router.mu; ordinary presentation is once, Close is stable
}

type codexPromotion struct {
	slot     *threadSlot
	sequence uint64
	memberID string
	ctx      context.Context
	cancel   context.CancelFunc
	result   *codexRetirement
}

const codexSelectionGrace = 50 * time.Millisecond

var errCodexRouterClosed = errors.New("Codex connector is closed")

type codexCallSequenceKey struct{}

func newBYOCRouter(ctx context.Context, validate subjectValidator, factory preparedRoomFactory, enroll codexEnrollFunc) *byocRouter {
	ctx, cancel := context.WithCancel(ctx)
	return &byocRouter{ctx: ctx, cancel: cancel, validate: validate, factory: factory, enroll: enroll,
		slots: make(map[string]*threadSlot), selection: make(chan struct{}, 1), handoffWait: time.Second}
}

// Latest intent advances before acquiring selection deliberately: a caller
// that needs pull-only fallback still owns eventual promotion. New intent
// cancels the old promotion, never its already committed foreground effect.
func (router *byocRouter) selectCallLocked(sequence uint64) {
	if sequence > router.selectedCall {
		router.selectedCall = sequence
		if router.promotion != nil {
			router.promotion.cancel()
			router.promotion = nil
		}
	}
}

func waitCodexDone(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	default:
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func acquireCodex(ctx context.Context, gate chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Every admitted operation is registered before Close can begin its drain.
// The request and router cancel setup before it can wait on slot ownership.
func (router *byocRouter) begin(ctx context.Context, request *mcp.CallToolRequest) (context.Context, *threadSlot, func(), error) {
	subject, err := trustedThreadID(request)
	if err != nil {
		return nil, nil, nil, err
	}
	if router.validate != nil {
		if err := router.validate(subject); err != nil {
			return nil, nil, nil, fmt.Errorf("validate Codex root thread: %w", err)
		}
	}
	router.mu.Lock()
	if router.closed || router.ctx.Err() != nil {
		router.mu.Unlock()
		return nil, nil, nil, errCodexRouterClosed
	}
	slot := router.slots[subject]
	if slot == nil {
		slot = &threadSlot{subject: subject, gate: make(chan struct{}, 1)}
		slot.pins, _ = connectorchat.NewPinOwner(nil)
		router.slots[subject] = slot
	}
	router.operations.Add(1)
	router.nextCall++
	sequence := router.nextCall
	slot.holds++
	slot.lastUsed = sequence
	router.mu.Unlock()
	opCtx, cancel := context.WithCancel(router.ctx)
	opCtx = context.WithValue(opCtx, codexCallSequenceKey{}, sequence)
	stop := context.AfterFunc(ctx, cancel)
	if ctx.Err() != nil {
		cancel()
	}
	finish := func() {
		stop()
		cancel()
		router.releaseSlot(slot)
		router.operations.Done()
	}
	if err := acquireCodex(opCtx, slot.gate); err != nil {
		finish()
		return nil, nil, nil, err
	}
	return opCtx, slot, func() { <-slot.gate; finish() }, nil
}

// releaseSlot ends one hold on the slot and drops idle state beyond the bound.
func (router *byocRouter) releaseSlot(slot *threadSlot) {
	router.mu.Lock()
	slot.holds--
	router.nextCall++
	slot.lastUsed = router.nextCall
	router.evictIdleLocked()
	router.mu.Unlock()
}

// evictIdleLocked drops the least recently used idle slots while more than
// codexIdleThreads are idle. A slot is idle when nothing holds it and it
// isn't the active attachment; its next call starts as after a connector start.
func (router *byocRouter) evictIdleLocked() {
	if len(router.slots) <= codexIdleThreads {
		return
	}
	idle := make([]*threadSlot, 0, len(router.slots))
	for _, slot := range router.slots {
		if slot.holds == 0 && (router.active == nil || router.active.slot != slot) {
			idle = append(idle, slot)
		}
	}
	if len(idle) <= codexIdleThreads {
		return
	}
	sort.Slice(idle, func(i, j int) bool { return idle[i].lastUsed < idle[j].lastUsed })
	for _, slot := range idle[:len(idle)-codexIdleThreads] {
		delete(router.slots, slot.subject)
	}
}

func (router *byocRouter) retireLocked(attachment *threadAttachment) *codexRetirement {
	a := attachment.room.Attachment()
	router.rememberRefusalLocked(attachment.slot, &connectorchat.PinnedMember{MemberID: a.MemberID, AuthorityEpoch: a.AuthorityEpoch}, attachment.room.TerminalCause())
	attachment.retired = true
	attachment.slot.holds++
	if router.active == attachment {
		router.active = nil
	}
	router.pruneRetirementsLocked()
	record := &codexRetirement{done: make(chan struct{})}
	router.retirements = append(router.retirements, record)
	go func() {
		attachment.cancel()
		// Close permanently fences the room before waiting, and never retries
		// deletion. Completion includes tools and the watcher, not just pumpDone.
		record.err = attachment.room.Close(context.Background())
		attachment.operations.Wait()
		<-attachment.watchDone
		attachment.slot.cache.capture(attachment.room)
		attachment.slot.cache.release(attachment.room)
		router.releaseSlot(attachment.slot)
		close(record.done)
	}()
	return record
}

func (router *byocRouter) pruneRetirementsLocked() {
	retained := router.retirements[:0]
	for _, record := range router.retirements {
		select {
		case <-record.done:
			if record.err == nil {
				continue
			}
		default:
		}
		retained = append(retained, record)
	}
	router.retirements = retained
}

// Discarded preparation is also owned until cleanup completes. It can never
// start a pump; Close still reports its one retained cleanup result.
func (router *byocRouter) discard(room pushRoom, cancel context.CancelFunc) *codexRetirement {
	router.mu.Lock()
	router.pruneRetirementsLocked()
	record := &codexRetirement{done: make(chan struct{})}
	router.retirements = append(router.retirements, record)
	router.mu.Unlock()
	go func() { cancel(); record.err = room.Close(context.Background()); close(record.done) }()
	return record
}

func (router *byocRouter) watch(attachment *threadAttachment) {
	defer close(attachment.watchDone)
	select {
	case <-attachment.ctx.Done():
	case <-attachment.room.Fenced():
		router.mu.Lock()
		if !attachment.retired {
			router.retireLocked(attachment)
		}
		router.mu.Unlock()
	}
}

func roomFenceError(room pushRoom) error {
	select {
	case <-room.Fenced():
		if cause := room.TerminalCause(); cause != nil {
			return enrollmentHint(cause)
		}
		return errLocalRoomClosed
	default:
		return nil
	}
}

// A late old-room fence cannot poison a freshly joined incarnation. Pins are
// leaf-lock state; all refusal accesses are serialized by router.mu.
func (router *byocRouter) rememberRefusalLocked(slot *threadSlot, pin *connectorchat.PinnedMember, err error) {
	if !errors.Is(err, localroom.ErrMemberDismissed) && !errors.Is(err, connectorchat.ErrPinConflict) {
		return
	}
	current := slot.pins.Pin()
	if (current == nil) != (pin == nil) || (current != nil && *current != *pin) {
		return
	}
	slot.refusal = enrollmentHint(err)
}

func (router *byocRouter) rememberRefusal(slot *threadSlot, pin *connectorchat.PinnedMember, err error) {
	router.mu.Lock()
	defer router.mu.Unlock()
	router.rememberRefusalLocked(slot, pin, err)
}

func (router *byocRouter) borrow(ctx context.Context, slot *threadSlot, expectedMember string) (*threadAttachment, func(), error) {
	router.mu.Lock()
	refusal := slot.refusal
	router.mu.Unlock()
	if refusal != nil {
		return nil, nil, refusal
	}
	pin := slot.pins.Pin()
	a, release, err := router.prepareAndBorrow(ctx, slot, expectedMember)
	router.rememberRefusal(slot, pin, err)
	return a, release, err
}

func (router *byocRouter) prepareAndBorrow(ctx context.Context, slot *threadSlot, expectedMember string) (*threadAttachment, func(), error) {
	sequence, _ := ctx.Value(codexCallSequenceKey{}).(uint64)
	router.mu.Lock()
	attachment := router.active
	if attachment != nil && attachment.slot == slot && !attachment.retired {
		if expectedMember != "" && attachment.room.Attachment().MemberID != expectedMember {
			router.mu.Unlock()
			return nil, nil, errors.New("join and reattach returned different members")
		}
		if err := roomFenceError(attachment.room); err != nil {
			router.retireLocked(attachment)
			router.mu.Unlock()
			return nil, nil, err
		}
		attachment.operations.Add(1)
		router.selectCallLocked(sequence)
		router.mu.Unlock()
		return attachment, attachment.operations.Done, nil
	}
	router.mu.Unlock()

	setup, cancelSetup := context.WithTimeout(ctx, codexSetupBudget)
	defer cancelSetup()
	lifetime, cancelRoom := context.WithCancel(router.ctx)
	lifetime = connectorchat.WithPinOwner(lifetime, slot.pins)
	room, err := router.factory(setup, lifetime, slot.subject)
	if err != nil {
		cancelRoom()
		if room != nil {
			router.discard(room, cancelRoom)
		}
		return nil, nil, enrollmentHint(err)
	}
	if room == nil {
		cancelRoom()
		return nil, nil, errors.New("Codex room factory returned no room")
	}
	installed := false
	defer func() {
		if !installed {
			router.discard(room, cancelRoom)
		}
	}()
	if err := setup.Err(); err != nil {
		return nil, nil, err
	}
	if room.Attachment().NativeSubject != slot.subject {
		return nil, nil, errors.New("Teamup attachment identity does not match the verified Codex thread")
	}
	if room.Attachment().MemberID == "" || (expectedMember != "" && room.Attachment().MemberID != expectedMember) {
		return nil, nil, errors.New("join and reattach returned different or missing members")
	}
	if err := observeRouterPin(lifetime, room); err != nil {
		return nil, nil, err
	}
	if err := roomFenceError(room); err != nil {
		return nil, nil, err
	}
	// Enrollment permits ordinary access independently of push selection.
	// Selection contention has a short grace. Once this caller owns handoff,
	// retirement has a separate real bound. A slower handoff uses pull-only
	// access now and schedules one router-owned promotion after its cleanup.
	fallback := func() (*threadAttachment, func(), error) {
		if err := setup.Err(); err != nil {
			return nil, nil, err
		}
		installed = true // ownership passes to callInSlot, not router.active
		return &threadAttachment{slot: slot, room: room, ctx: lifetime, cancel: cancelRoom, transient: true}, func() {}, nil
	}
	router.mu.Lock()
	older := sequence < router.selectedCall
	if !older {
		router.selectCallLocked(sequence)
	}
	router.mu.Unlock()
	if older {
		return fallback()
	}
	selectionCtx, cancelSelection := context.WithTimeout(setup, codexSelectionGrace)
	defer cancelSelection()
	if err := acquireCodex(selectionCtx, router.selection); err != nil {
		return fallback()
	}
	defer func() { <-router.selection }()
	router.mu.Lock()
	if router.closed || setup.Err() != nil {
		router.mu.Unlock()
		return nil, nil, errCodexRouterClosed
	}
	if sequence < router.selectedCall {
		router.mu.Unlock()
		return fallback()
	}
	if router.active != nil {
		router.retireLocked(router.active)
	}
	records := append([]*codexRetirement(nil), router.retirements...)
	router.mu.Unlock()
	handoffCtx, cancelHandoff := context.WithTimeout(setup, router.handoffWait)
	defer cancelHandoff()
	for _, record := range records {
		// Completed cleanup errors are retained for diagnostics/Close but do
		// not confer native ownership or block future push (owner's A1).
		if err := waitCodexDone(handoffCtx, record.done); err != nil {
			return fallback()
		}
	}
	router.mu.Lock()
	if router.closed || setup.Err() != nil {
		router.mu.Unlock()
		return nil, nil, errCodexRouterClosed
	}
	if sequence < router.selectedCall {
		router.mu.Unlock()
		return fallback()
	}
	router.generation++
	router.selectedCall = sequence
	attachment = &threadAttachment{slot: slot, room: room, ctx: lifetime, cancel: cancelRoom,
		generation: router.generation, watchDone: make(chan struct{})}
	router.active = attachment
	attachment.operations.Add(1)
	installed = true
	router.mu.Unlock()
	go router.watch(attachment)
	if err := room.startPush(); err != nil {
		attachment.operations.Done()
		router.mu.Lock()
		if !attachment.retired {
			router.retireLocked(attachment)
		}
		router.mu.Unlock()
		return nil, nil, err
	}
	return attachment, attachment.operations.Done, nil
}

func (router *byocRouter) callInSlot(ctx context.Context, slot *threadSlot, present bool, expectedMember string, effect func(context.Context, pushRoom) (map[string]any, error)) (value map[string]any, err error) {
	attachment, release, err := router.borrow(ctx, slot, expectedMember)
	if err != nil {
		return nil, err
	}
	defer release()
	defer func() {
		a := attachment.room.Attachment()
		pin := &connectorchat.PinnedMember{MemberID: a.MemberID, AuthorityEpoch: a.AuthorityEpoch}
		router.rememberRefusal(slot, pin, err)
		router.rememberRefusal(slot, pin, attachment.room.TerminalCause())
		if attachment.transient {
			record := router.discard(attachment.room, attachment.cancel)
			cleanupCtx, cancel := context.WithTimeout(context.Background(), localRequestTimeout)
			defer cancel()
			if waitErr := waitCodexDone(cleanupCtx, record.done); waitErr != nil && err == nil && value != nil {
				value["attachment_cleanup"] = fmt.Sprintf("pull-only attachment cleanup incomplete: %v", waitErr)
			}
			slot.cache.release(attachment.room)
			sequence, _ := ctx.Value(codexCallSequenceKey{}).(uint64)
			router.schedulePromotion(slot, sequence, attachment.room.Attachment().MemberID)
		}
		if present && err == nil && value != nil {
			if cleanup := router.cleanupOutcome(); cleanup != nil {
				if previous, _ := value["attachment_cleanup"].(string); previous != "" {
					cleanup = errors.Join(errors.New(previous), cleanup)
				}
				value["attachment_cleanup"] = cleanup.Error()
			}
		}
	}()
	opCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(attachment.ctx, cancel)
	defer func() { stop(); cancel() }()
	router.mu.Lock()
	current := !router.closed && (attachment.transient || router.active == attachment) && !attachment.retired && ctx.Err() == nil && attachment.ctx.Err() == nil
	router.mu.Unlock()
	if !current {
		return nil, errors.New("the captured Codex attachment was retired before this operation")
	}
	if err := roomFenceError(attachment.room); err != nil {
		return nil, err
	}
	slot.cache.activate(attachment.room)
	value, err = effect(opCtx, attachment.room)
	slot.cache.capture(attachment.room)
	if err == nil && value != nil {
		value["push"] = !attachment.transient
		value["access"], value["presence_scope"] = "push", "latest_verified_call"
		if attachment.transient {
			value["access"], value["presence_scope"] = "pull_only", "tool_call"
		}
	}
	// Do not turn a committed effect into a failure on a later switch/cleanup.
	return value, err
}

func (router *byocRouter) cleanupOutcome() error {
	router.mu.Lock()
	defer router.mu.Unlock()
	var result error
	for _, record := range router.outcomesLocked() {
		select {
		case <-record.done:
			if record.err != nil && !record.reported {
				record.reported = true
				result = errors.Join(result, record.err)
			}
		default:
		}
	}
	return result
}

func (router *byocRouter) outcomesLocked() []*codexRetirement {
	records := append([]*codexRetirement(nil), router.retirements...)
	for _, promotion := range router.promotions {
		records = append(records, promotion.result)
	}
	return records
}

// A promotion performs one fresh reattach, never a join or a foreground effect.
// Waiting for previous owners does not hold the slot or selection semaphore;
// Close or a newer enrolled caller cancels it. Setup itself is bounded.
func (router *byocRouter) schedulePromotion(slot *threadSlot, sequence uint64, memberID string) {
	router.mu.Lock()
	if router.closed || router.ctx.Err() != nil || slot.refusal != nil || sequence != router.selectedCall ||
		(router.active != nil && router.active.slot == slot && !router.active.retired) {
		router.mu.Unlock()
		return
	}
	if router.promotion != nil && router.promotion.sequence == sequence {
		router.mu.Unlock()
		return
	}
	retained := router.promotions[:0]
	for _, previous := range router.promotions {
		select {
		case <-previous.result.done:
			if previous.result.err == nil {
				continue
			}
		default:
		}
		retained = append(retained, previous)
	}
	router.promotions = retained
	ctx, cancel := context.WithCancel(router.ctx)
	promotion := &codexPromotion{slot: slot, sequence: sequence, memberID: memberID,
		ctx: ctx, cancel: cancel, result: &codexRetirement{done: make(chan struct{})}}
	router.promotion = promotion
	router.promotions = append(router.promotions, promotion)
	router.operations.Add(1) // admitted under the same lock as Close
	slot.holds++
	router.mu.Unlock()
	go func() {
		defer router.operations.Done()
		defer router.releaseSlot(slot)
		defer cancel()
		err := router.promote(promotion)
		if err != nil && !(errors.Is(err, context.Canceled) && ctx.Err() != nil) {
			promotion.result.err = fmt.Errorf("Codex push promotion failed: %w", err)
		}
		router.mu.Lock()
		if router.promotion == promotion {
			router.promotion = nil
		}
		router.mu.Unlock()
		close(promotion.result.done)
	}()
}

func (router *byocRouter) promote(promotion *codexPromotion) (resultErr error) {
	pin := promotion.slot.pins.Pin()
	defer func() { router.rememberRefusal(promotion.slot, pin, resultErr) }()
	ctx := promotion.ctx
	for {
		if err := acquireCodex(ctx, promotion.slot.gate); err != nil {
			return err
		}
		if err := acquireCodex(ctx, router.selection); err != nil {
			<-promotion.slot.gate
			return err
		}
		release := func() { <-router.selection; <-promotion.slot.gate }
		router.mu.Lock()
		if router.closed || ctx.Err() != nil || router.selectedCall != promotion.sequence {
			router.mu.Unlock()
			release()
			return context.Canceled
		}
		if promotion.slot.refusal != nil {
			err := promotion.slot.refusal
			router.mu.Unlock()
			release()
			return err
		}
		if router.active != nil {
			if router.active.slot == promotion.slot && !router.active.retired {
				router.mu.Unlock()
				release()
				return nil
			}
			router.retireLocked(router.active)
		}
		records := append([]*codexRetirement(nil), router.retirements...)
		unfinished := false
		for _, record := range records {
			select {
			case <-record.done:
			default:
				unfinished = true
			}
		}
		router.mu.Unlock()
		if unfinished {
			release()
			for _, record := range records {
				if err := waitCodexDone(ctx, record.done); err != nil {
					return err
				}
			}
			continue // recheck new ownership before preparing anything
		}
		defer release()
		// A promotion follows a tool call, but is not itself a use: it only
		// finds a running server and never starts one after a down.
		setup, cancelSetup := context.WithTimeout(connectorchat.Passive(ctx), codexSetupBudget)
		defer cancelSetup()
		lifetime, cancelRoom := context.WithCancel(router.ctx)
		lifetime = connectorchat.WithPinOwner(lifetime, promotion.slot.pins)
		room, err := router.factory(setup, lifetime, promotion.slot.subject)
		installed := false
		defer func() {
			if !installed {
				cancelRoom()
				if room != nil {
					router.discard(room, cancelRoom)
				}
			}
		}()
		if err != nil {
			return enrollmentHint(err)
		}
		if room == nil {
			return errors.New("Codex promotion factory returned no room")
		}
		if room.Attachment().NativeSubject != promotion.slot.subject || room.Attachment().MemberID != promotion.memberID {
			return errors.New("Codex promotion attachment identity changed")
		}
		if err := observeRouterPin(lifetime, room); err != nil {
			return err
		}
		if err := roomFenceError(room); err != nil {
			return err
		}
		if err := setup.Err(); err != nil {
			return err
		}
		router.mu.Lock()
		if router.closed || setup.Err() != nil || router.selectedCall != promotion.sequence {
			router.mu.Unlock()
			return context.Canceled
		}
		router.generation++
		attachment := &threadAttachment{slot: promotion.slot, room: room, ctx: lifetime,
			cancel: cancelRoom, generation: router.generation, watchDone: make(chan struct{})}
		attachment.operations.Add(1) // retirement includes this startPush owner
		router.active = attachment
		installed = true
		router.mu.Unlock()
		go router.watch(attachment)
		err = room.startPush()
		attachment.operations.Done()
		if err != nil {
			router.mu.Lock()
			if !attachment.retired {
				router.retireLocked(attachment)
			}
			router.mu.Unlock()
		}
		return err
	}
}

func (router *byocRouter) Close(ctx context.Context) error {
	router.cancel() // setup cancellation precedes the owner lock
	router.mu.Lock()
	router.closed = true
	if router.active != nil {
		router.retireLocked(router.active)
	}
	router.drainOnce.Do(func() {
		router.drainDone = make(chan struct{})
		go func() { router.operations.Wait(); close(router.drainDone) }()
	})
	done := router.drainDone
	router.mu.Unlock()
	err := waitCodexDone(ctx, done)
	// After admission drains, every late preparation has registered cleanup.
	router.mu.Lock()
	records := router.outcomesLocked()
	router.mu.Unlock()
	for _, record := range records {
		if waitErr := waitCodexDone(ctx, record.done); waitErr != nil {
			err = errors.Join(err, fmt.Errorf("Codex retirement incomplete: %w", waitErr))
			continue
		}
		err = errors.Join(err, record.err)
	}
	return err
}

func (router *byocRouter) NewServer() *mcp.Server {
	implementation := codexMCPImplementation()
	server := mcp.NewServer(&implementation, &mcp.ServerOptions{
		Instructions: "Teamup is a local chatroom. Explicitly join this conversation once with join; room tools never enroll or restore it. Identity comes from Codex-owned thread metadata, not arguments. Push follows the latest verified enrolled room call or start/resume/clear SessionStart hook, ordered by arrival. A wake-up is only a hint: read inbox for new messages. Send returns at durable admission. Channel instruction changes arrive with successful ordinary results where they fit."})
	mcp.AddTool(server, &mcp.Tool{Name: "attach", Description: "SessionStart hook entry: explains join, and on start, resume or clear makes a best-effort passive reattach of an enrolled thread. It never enrolls, and compaction never reattaches."}, router.attach)
	mcp.AddTool(server, &mcp.Tool{Name: sessionEventTool, Description: sessionEventDescription}, router.sessionEvent)
	connectorchat.HideHookTools(server)
	connectorchat.AddCheckedTool(server, &mcp.Tool{Name: "join", Description: "Deliberately join this verified root conversation. Reuse the same idempotency_key only to retry the same join intent; an optional session_id must match Codex metadata."}, func(ctx context.Context, req *mcp.CallToolRequest, in connectorchat.JoinRequest) (*mcp.CallToolResult, any, error) {
		result, value, err := router.join(ctx, req, in)
		if result != nil || err != nil {
			return result, nil, err
		}
		return nil, value, nil
	})
	connectorchat.AddCheckedTool(server, &mcp.Tool{Name: "status", Description: "Reattach an enrolled conversation and report its identity; an unjoined conversation gets a join hint."}, router.status)
	connectorchat.AddMailboxTools(server, connectorchat.MailboxToolHandlers{RoomSnapshot: router.roomSnapshot, ReadInstructions: router.readInstructions,
		History: router.history, Inbox: router.inbox, Message: router.message, Send: router.send, Leave: router.leave,
		ReactAdd: router.reactAdd, ReactRemove: router.reactRemove, Reactions: router.reactions,
		QuestionSubmit: router.questionSubmit, QuestionWithdraw: router.questionWithdraw, QuestionBatches: router.questionBatches})
	connectorchat.AddRoomAdminTools(server, router.roomAdmin)
	return server
}

type sessionStartOutput struct {
	HookSpecificOutput struct {
		HookEventName     string `json:"hookEventName"`
		AdditionalContext string `json:"additionalContext"`
	} `json:"hookSpecificOutput"`
}

func (router *byocRouter) attach(ctx context.Context, request *mcp.CallToolRequest, input attachInput) (*mcp.CallToolResult, sessionStartOutput, error) {
	subject, err := trustedThreadID(request)
	if err != nil {
		return nil, sessionStartOutput{}, err
	}
	if input.NativeSubject != subject {
		return nil, sessionStartOutput{}, errors.New("native_subject does not match Codex-owned thread metadata")
	}
	if input.Source == "" || strings.TrimSpace(input.Source) != input.Source || len(input.Source) > 64 {
		return nil, sessionStartOutput{}, errors.New("invalid SessionStart source")
	}
	ctx, slot, finish, err := router.begin(ctx, request)
	if err != nil {
		return nil, sessionStartOutput{}, err
	}
	defer finish()
	if err := ctx.Err(); err != nil {
		return nil, sessionStartOutput{}, err
	}
	// A start, resume or clear is the user activating this verified thread,
	// so an enrolled thread becomes available again now, not on its first
	// room call. Compaction can run inside an older ongoing turn, so it is
	// not an activation and must never take push from another thread. The
	// lookup is passive: it never joins and never starts the server. It
	// presents nothing, so instructions stay for the first room-tool result.
	// A thread that is not joined, or a server that is down, is left to that
	// call. Selection follows hook arrival; Codex supplies no activation
	// order, so a delayed hook is ordered by when it arrives.
	if reattachingSource(input.Source) {
		_, _ = router.callInSlot(connectorchat.Passive(ctx), slot, false, "", func(context.Context, pushRoom) (map[string]any, error) {
			return map[string]any{}, nil
		})
	}
	value := sessionStartOutput{}
	value.HookSpecificOutput.HookEventName = "SessionStart"
	value.HookSpecificOutput.AdditionalContext = "Teamup participation is deliberate: if this conversation is not enrolled, call join with a caller-chosen idempotency_key. Identity is detected from Codex-owned metadata; no UUID entry is needed. An enrolled conversation gets a best-effort passive reattach when it starts or resumes; its room calls are the fallback. Forks join separately."
	return nil, value, nil
}

// reattachingSource reports whether a SessionStart source is a user
// activation of the thread.
func reattachingSource(source string) bool {
	switch source {
	case "startup", "resume", "clear":
		return true
	}
	return false
}

type codexJoinOutput struct {
	Outcome            string                          `json:"outcome"`
	Replayed           bool                            `json:"replayed"`
	MemberID           string                          `json:"member_id,omitempty"`
	AuthorityEpoch     int64                           `json:"authority_epoch,omitempty"`
	EnrollmentRevision int64                           `json:"enrollment_revision"`
	Access             string                          `json:"access,omitempty"`
	PresenceScope      string                          `json:"presence_scope,omitempty"`
	Reason             string                          `json:"reason,omitempty"`
	AttachmentCleanup  string                          `json:"attachment_cleanup,omitempty"`
	RoomInstructions   *connectorchat.RoomInstructions `json:"room_instructions,omitempty"`
	Guidance           string                          `json:"guidance,omitempty"`
}

func (router *byocRouter) join(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.JoinRequest) (*mcp.CallToolResult, codexJoinOutput, error) {
	if err := connectorchat.ValidateJoinKey(input.IdempotencyKey); err != nil {
		return nil, codexJoinOutput{}, err
	}
	subject, err := trustedThreadID(request)
	if err != nil {
		return nil, codexJoinOutput{}, err
	}
	if _, err := connectorchat.VerifySuppliedSubject(subject, input.SessionID); err != nil {
		return nil, codexJoinOutput{}, err
	}
	ctx, slot, finish, err := router.begin(ctx, request)
	if err != nil {
		return nil, codexJoinOutput{}, err
	}
	defer finish()
	policy, err := router.projectSettings(ctx)
	if err != nil {
		return nil, codexJoinOutput{}, err
	}
	if err := policy.Validate(); err != nil {
		return nil, codexJoinOutput{}, err
	}
	p := connectorchat.MailboxPresentation{MaxBytes: int(policy.MaxToolResultBytes), EncodedSize: connectorchat.MailboxMCPTextSizer(request, codexMCPImplementation())}
	joinCtx, cancel := context.WithTimeout(ctx, codexSetupBudget)
	result, err := router.enroll(joinCtx, subject, input.IdempotencyKey)
	cancel()
	if err != nil {
		return nil, codexJoinOutput{}, err
	}
	value := codexJoinOutput{Outcome: string(result.Outcome), Replayed: result.Replayed, MemberID: result.MemberID, AuthorityEpoch: result.AuthorityEpoch, EnrollmentRevision: result.EnrollmentRevision}
	switch result.Outcome {
	case localroom.JoinDismissed, localroom.JoinRefusedDismissed, localroom.JoinManagedOwned:
		return nil, value, nil
	case localroom.JoinEnrolled:
	default:
		return nil, codexJoinOutput{}, errors.New("unknown Teamup enrollment outcome")
	}
	if result.RoomInstructions == nil {
		return nil, value, errors.New("enrolled join omitted current room policy")
	}
	if err := result.RoomInstructions.Validate(); err != nil {
		return nil, value, err
	}

	value.RoomInstructions = result.RoomInstructions
	if result.RoomInstructions.Revision > 0 {
		value.Guidance = connectorchat.RoomPolicyGuidance
	}
	changed, err := slot.pins.ApplyJoin(connectorchat.PinnedMember{MemberID: result.MemberID, AuthorityEpoch: result.AuthorityEpoch}, result.Replayed)
	if err != nil {
		router.rememberRefusal(slot, slot.pins.Pin(), err)
		return nil, value, err
	}
	router.mu.Lock()
	if changed {
		if router.active != nil && router.active.slot == slot {
			router.retireLocked(router.active)
		}
	}
	if !result.Replayed {
		slot.refusal = nil
	}
	router.mu.Unlock()
	ready, err := router.callInSlot(ctx, slot, false, result.MemberID, func(ctx context.Context, room pushRoom) (map[string]any, error) {
		if err := room.ensureConnected(ctx); err != nil {
			return nil, err
		}
		if room.Attachment().MemberID != result.MemberID || room.Attachment().AuthorityEpoch != result.AuthorityEpoch {
			return nil, errors.New("join and reattach returned different members")
		}
		return map[string]any{}, nil
	})
	value.Outcome = "joined_ready"
	if ready != nil {
		value.Access, _ = ready["access"].(string)
		value.PresenceScope, _ = ready["presence_scope"].(string)
		value.AttachmentCleanup, _ = ready["attachment_cleanup"].(string)
	}
	if err != nil {
		value.Outcome, value.Reason = "joined_offline", err.Error()
		value.Access = ""
	}
	if cleanup := router.cleanupOutcome(); cleanup != nil {
		if value.AttachmentCleanup != "" {
			cleanup = errors.Join(errors.New(value.AttachmentCleanup), cleanup)
		}
		value.AttachmentCleanup = cleanup.Error()
	}
	base, renderErr := connectorchat.RenderMailboxReceipt(value, p)
	if renderErr != nil {
		return nil, value, renderErr
	}
	output, _, renderErr := connectorchat.MailboxMCPText(base.Text)
	if renderErr != nil {
		return nil, value, renderErr
	}
	slot.cache.mu.Lock()
	shown := &connectorchat.PresentedRoomInstructions{Instructions: result.RoomInstructions.Clone()}
	if pending := slot.cache.policyPending; pending != nil && pending.Instructions.Equal(shown.Instructions) {
		shown.SessionGeneration = pending.SessionGeneration
	}
	slot.cache.consumePolicy(shown)
	slot.cache.mu.Unlock()
	return output, value, nil
}

func (router *byocRouter) status(ctx context.Context, request *mcp.CallToolRequest, input statusInput) (*mcp.CallToolResult, any, error) {
	return connectorchat.RunStatus(ctx, func(ctx context.Context, bound *connectorchat.StatusBound) (*mcp.CallToolResult, any, error) {
		return router.statusCall(ctx, bound, request, input)
	})
}

func (router *byocRouter) statusCall(ctx context.Context, bound *connectorchat.StatusBound, request *mcp.CallToolRequest, _ statusInput) (*mcp.CallToolResult, any, error) {
	return router.receiptWithProblems(ctx, request, func(ctx context.Context, room pushRoom) (map[string]any, error) {
		if err := room.ensureConnected(ctx); err != nil {
			return nil, err
		}
		attachment := room.Attachment()
		return map[string]any{"attached": true, "connected": room.isConnected(), "member_id": attachment.MemberID, "authority_epoch": attachment.AuthorityEpoch, "native_subject": attachment.NativeSubject}, nil
	}, true, bound)
}

func (router *byocRouter) roomSnapshot(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.SnapshotRequest) (*mcp.CallToolResult, any, error) {
	return router.mailboxEntry(ctx, request, "room_snapshot", input)
}

func (router *byocRouter) history(ctx context.Context, request *mcp.CallToolRequest, input historyRequest) (*mcp.CallToolResult, any, error) {
	return router.mailboxEntry(ctx, request, "history", input)
}

func (router *byocRouter) inbox(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.MailboxRequest) (*mcp.CallToolResult, any, error) {
	return router.mailboxEntry(ctx, request, "inbox", input)
}

func (router *byocRouter) message(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.MessageRequest) (*mcp.CallToolResult, any, error) {
	return router.mailboxEntry(ctx, request, "message", input)
}

func (router *byocRouter) readInstructions(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.ReadInstructionsRequest) (*mcp.CallToolResult, any, error) {
	return router.mailboxEntry(ctx, request, "read_instructions", input)
}

func (router *byocRouter) send(ctx context.Context, request *mcp.CallToolRequest, input sendRequest) (*mcp.CallToolResult, any, error) {
	if err := connectorchat.ValidateSend(input); err != nil {
		return nil, nil, err
	}

	return router.receipt(ctx, request, func(ctx context.Context, room pushRoom) (map[string]any, error) { return room.send(ctx, input) })
}

// roomAdmin runs one coordinator room-administration tool on the verified
// thread's room, through the same receipt path as send.
func (router *byocRouter) roomAdmin(ctx context.Context, request *mcp.CallToolRequest, tool string, raw []byte) (*mcp.CallToolResult, any, error) {
	if _, err := connectorchat.EncodeRoomAdmin(tool, raw); err != nil {
		return nil, nil, err
	}
	return router.receipt(ctx, request, func(ctx context.Context, room pushRoom) (map[string]any, error) {
		return connectorchat.ExecuteRoomAdmin(ctx, room, tool, raw)
	})
}

// Presentation survives replacing a Room. Full assigned context detects
// removals; update batches preserve events arriving between snapshots.
type instructionCache struct {
	mu            sync.Mutex
	pin           connectorchat.PinnedMember
	known         map[string]Instruction
	pending       map[string]Instruction
	policySource  roomPolicyRoom
	policyKnown   *connectorchat.RoomInstructions
	policyPending *connectorchat.PresentedRoomInstructions
}

func (cache *instructionCache) capture(room mailboxRoom) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if source, ok := room.(roomPolicyRoom); ok && cache.policySource != nil && source != cache.policySource {
		return
	}
	attachment := room.Attachment()
	pin := connectorchat.PinnedMember{MemberID: attachment.MemberID, AuthorityEpoch: attachment.AuthorityEpoch}
	if cache.pin != pin {
		cache.known, cache.pending = nil, nil
		cache.policyKnown, cache.policyPending = nil, nil
		cache.pin = pin
	}
	if cache.known == nil {
		cache.known = make(map[string]Instruction)
		cache.pending = make(map[string]Instruction)
	}
	cache.capturePolicy(room)
	current := make(map[string]Instruction)
	for _, value := range room.Attachment().Instructions {
		current[value.ChannelID] = value
	}
	for id, old := range cache.known {
		if _, exists := current[id]; !exists && !old.Removed {
			old.Text, old.Removed = "", true
			cache.pending[id] = old
			cache.known[id] = old
		}
	}
	for _, value := range current {
		cache.merge(value)
	}
	for _, value := range room.PendingInstructionUpdates() {
		cache.merge(value)
	}
}

func observeRouterPin(ctx context.Context, room pushRoom) error {
	attachment := room.Attachment()
	return connectorchat.ObservePinnedAttachment(ctx, connectorchat.PinnedMember{MemberID: attachment.MemberID, AuthorityEpoch: attachment.AuthorityEpoch})
}

func (cache *instructionCache) merge(value Instruction) {
	old, exists := cache.known[value.ChannelID]
	if exists && value.Revision < old.Revision {
		return
	}
	if !exists || old != value {
		cache.pending[value.ChannelID] = value
		cache.known[value.ChannelID] = value
	}
}

func (cache *instructionCache) present(base connectorchat.RenderedMailbox, p connectorchat.MailboxPresentation) (connectorchat.RenderedMailbox, *mcp.CallToolResult, error) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	values := make([]Instruction, 0, len(cache.pending))
	for _, value := range cache.pending {
		values = append(values, value)
	}
	sort.Slice(values, func(i, j int) bool { return values[i].ChannelID < values[j].ChannelID })
	rendered := base
	var err error
	if !base.RoomPolicyRead && base.PresentedRoomInstructions == nil {
		rendered, err = connectorchat.DecorateRoomInstructions(rendered, cache.policyPending, p)
		if err != nil {
			return connectorchat.RenderedMailbox{}, nil, err
		}
	}
	if !base.RoomPolicyRead {
		rendered, err = connectorchat.DecorateMailboxInstructions(rendered, values, p)
		if err != nil {
			return connectorchat.RenderedMailbox{}, nil, err
		}
		if cache.policySource != nil {
			if rendered, err = connectorchat.DecorateBuildNotice(rendered, cache.policySource, p); err != nil {
				return connectorchat.RenderedMailbox{}, nil, err
			}
		}
	}
	// Construct the actual single-text result before committing either queue.
	output, _, err := connectorchat.MailboxMCPText(rendered.Text)
	if err != nil {
		return connectorchat.RenderedMailbox{}, nil, err
	}
	cache.consumePolicy(rendered.PresentedRoomInstructions)
	connectorchat.ConsumePresentedBuildNotice(cache.policySource, rendered.PresentedBuildNotice)
	for _, shown := range rendered.PresentedInstructions {
		pending, exists := cache.pending[shown.ChannelID]
		if exists && pending.Removed == shown.Removed && (shown.Revision > pending.Revision || shown.Revision == pending.Revision && shown.Text == pending.Text) {
			delete(cache.pending, shown.ChannelID)
		}
		if known, exists := cache.known[shown.ChannelID]; !exists || shown.Revision > known.Revision {
			cache.known[shown.ChannelID] = shown
		}
	}
	return rendered, output, nil
}

func (router *byocRouter) reactAdd(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.ReactInput) (*mcp.CallToolResult, any, error) {
	return router.mailboxEntry(ctx, request, connectorchat.ToolReactAdd, input)
}

func (router *byocRouter) reactRemove(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.ReactInput) (*mcp.CallToolResult, any, error) {
	return router.mailboxEntry(ctx, request, connectorchat.ToolReactRemove, input)
}

func (router *byocRouter) reactions(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.ReactionsRequest) (*mcp.CallToolResult, any, error) {
	return router.mailboxEntry(ctx, request, connectorchat.ToolReactions, input)
}

func (router *byocRouter) questionSubmit(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.QuestionBatchSubmitInput) (*mcp.CallToolResult, any, error) {
	return router.mailboxEntry(ctx, request, connectorchat.ToolQuestionBatchSubmit, input)
}

func (router *byocRouter) questionWithdraw(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.QuestionBatchWithdrawInput) (*mcp.CallToolResult, any, error) {
	return router.mailboxEntry(ctx, request, connectorchat.ToolQuestionBatchWithdraw, input)
}

func (router *byocRouter) questionBatches(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.QuestionBatchesRequest) (*mcp.CallToolResult, any, error) {
	return router.mailboxEntry(ctx, request, connectorchat.ToolQuestionBatches, input)
}

// Decision: select a source when the slot's foreground call starts. Serves:
// transient-borrow retention without late retirement capture replacing a new
// source. Evidence: retirement runs outside slot.gate. Alternatives: accept any
// capture (stale generations can clear new pending state), or durable receipts.
// Cost: one in-process source reference; no checkpoint or delivery proof.
func (cache *instructionCache) activate(room mailboxRoom) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.policySource, _ = room.(roomPolicyRoom)
}

// release lets go of room once it is closed, so an idle thread's cache holds
// its instructions and not the closed room with its whole context snapshot
// (R-5: an idle thread's state stays small).
func (cache *instructionCache) release(room mailboxRoom) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if source, ok := room.(roomPolicyRoom); ok && source == cache.policySource {
		cache.policySource = nil
	}
}

// capturePolicy runs under cache.mu; late capture from another source cannot
// change the active source or its pending token. Equal bootstrap state does not
// requeue an already shown policy from a previous pull-only borrow.
func (cache *instructionCache) capturePolicy(room mailboxRoom) {
	source, ok := room.(roomPolicyRoom)
	if !ok || source != cache.policySource {
		return
	}
	current := source.CurrentRoomInstructions()
	if current == nil {
		return
	}
	if cache.policyKnown != nil && cache.policyKnown.RoomID != current.RoomID {
		cache.policyKnown, cache.policyPending = nil, nil
	}
	if cache.policyKnown == nil || current.Revision > cache.policyKnown.Revision {
		copy := current.Clone()
		cache.policyKnown = &copy
		if current.Revision > 0 {
			cache.policyPending = &connectorchat.PresentedRoomInstructions{Instructions: current.Clone(), SessionGeneration: source.SessionGeneration()}
		}
	} else if cache.policyPending != nil {
		cache.policyPending.SessionGeneration = source.SessionGeneration()
	}
}

func (cache *instructionCache) consumePolicy(shown *connectorchat.PresentedRoomInstructions) {
	if shown == nil {
		return
	}
	pending := cache.policyPending
	if pending != nil && cache.policySource != nil && shown.SessionGeneration == pending.SessionGeneration && cache.policySource.SessionGeneration() == shown.SessionGeneration && pending.Instructions.Equal(shown.Instructions) {
		cache.policySource.ConsumePresentedRoomInstructions(shown)
		cache.policyPending = nil
	}
	// A newer actual explicit read may precede its event or next bootstrap. Keep
	// its actual version, never stamp it onto a different pending body.
	if cache.policyKnown == nil || cache.policyKnown.RoomID == shown.Instructions.RoomID && cache.policyKnown.Revision < shown.Instructions.Revision {
		copy := shown.Instructions.Clone()
		cache.policyKnown = &copy
	}
}
