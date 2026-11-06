package worker

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"sort"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// Host is the service event loop's actor registry. Its owner calls Dispatch,
// Connect and Heartbeat serially; worker state is exclusively inside Actors.
// Native work on one actor never holds a registry lock or another actor's
// mailbox. The executable uses this registry and the replacement store.
type Host struct {
	registryMu   sync.RWMutex
	bootMembers  []string
	async        bool
	receipts     []<-chan actorReply
	store        *HostStore
	room         HostConnection
	actors       map[string]*Actor
	makeActor    func(context.Context, WorkerRecord) (*Actor, error)
	reserve      func(context.Context, teamup.HostCommand) (WorkerRecord, error)
	now          func() time.Time
	capabilities map[string]teamup.AdapterCapabilities
}
type HostConnection interface {
	HostRoom
	ListPendingHostCommands(context.Context) ([]teamup.HostCommand, error)
	PutHostReport(context.Context, teamup.HostCapabilityReport) error
}

// EnableAsyncDispatch lets the service loop continue fetching and heartbeating
// while actors run native operations. Receipts remain retained and drained.
func (h *Host) EnableAsyncDispatch() { h.async = true }
func (h *Host) drain(ctx context.Context) error {
	if !h.async {
		return h.flush(ctx)
	}
	var failures []error
	for len(h.receipts) > 0 {
		select {
		case r := <-h.receipts[0]:
			h.receipts = h.receipts[1:]
			failures = append(failures, r.err)
		default:
			return errors.Join(failures...)
		}
	}
	return errors.Join(failures...)
}

type dispatchFailure string

func (r dispatchFailure) Error() string { return string(r) }
func Fail(text string) error            { return dispatchFailure(text) }

type dispatchRefusal string

func (r dispatchRefusal) Error() string { return string(r) }
func Refuse(text string) error          { return dispatchRefusal(text) }

func NewHost(ctx context.Context, s *HostStore, room HostConnection, makeActor func(context.Context, WorkerRecord) (*Actor, error), reserve func(context.Context, teamup.HostCommand) (WorkerRecord, error), now func() time.Time) (*Host, error) {
	if s == nil || room == nil || makeActor == nil || reserve == nil {
		return nil, errors.New("host dependencies are required")
	}
	if now == nil {
		now = time.Now
	}
	h := &Host{store: s, room: room, actors: map[string]*Actor{}, makeActor: makeActor, reserve: reserve, now: now}
	workers, err := s.loadWorkers(ctx)
	if err != nil {
		return nil, err
	}
	for _, w := range workers {
		h.bootMembers = append(h.bootMembers, w.MemberID)
		a, err := makeActor(ctx, w)
		if err != nil {
			h.Close()
			return nil, err
		}
		h.registryMu.Lock()
		h.actors[w.MemberID] = a
		h.registerAccountResume(ctx, a, w.MemberID, w.Adapter)
		h.registryMu.Unlock()
	}
	return h, nil
}
func (h *Host) Dispatch(ctx context.Context, c teamup.HostCommand) error {
	if h.actors[c.MemberID] == nil {
		if outcome, err := h.store.loadOutcome(ctx, c.ID); err == nil {
			return reportStoredOutcome(ctx, h.store, h.room, outcome, h.now)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if c.Kind != "create" && c.Kind != "add_existing" {
			o := outcomeRecord{CommandID: c.ID, MemberID: c.MemberID, Outcome: "failed", Text: "This machine has no record of this worker. Remove it and add it again.", RecordedAtUS: h.now().UTC().UnixMicro()}
			if c.Kind == "remove" {
				o.Outcome, o.Text, o.Result = "done", "", []byte(`{"type":"remove","conversation":"unchanged"}`)
			}
			if err := h.store.saveOutcome(ctx, o); err != nil {
				return err
			}
			return reportStoredOutcome(ctx, h.store, h.room, o, h.now)
		}
		w, err := h.reserve(ctx, c)
		if err != nil {
			o := outcomeRecord{CommandID: c.ID, MemberID: c.MemberID, Outcome: "refused", Text: peopleText(func(line string) { log.Print(line) }, c.ID, c.Kind, c.MemberID, err), RecordedAtUS: h.now().UTC().UnixMicro()}
			if e := h.store.saveOutcome(ctx, o); e != nil {
				return e
			}
			return reportStoredOutcome(ctx, h.store, h.room, o, h.now)
		}
		if w.MemberID != c.MemberID {
			return errors.New("reserved worker does not match command")
		}
		a, err := h.makeActor(ctx, w)
		if err != nil {
			return err
		}
		h.registryMu.Lock()
		h.actors[w.MemberID] = a
		h.registerAccountResume(ctx, a, w.MemberID, w.Adapter)
		h.registryMu.Unlock()
		if report, ok := h.capabilities[w.Adapter]; ok {
			receipt, err := a.post(ctx, ActorEvent{CapabilityReport: &report})
			if err != nil {
				return err
			}
			h.receipts = append(h.receipts, receipt)
		}
	}
	receipt, err := h.actors[c.MemberID].post(ctx, ActorEvent{Command: &c})
	if err != nil {
		return err
	}
	h.receipts = append(h.receipts, receipt)
	return nil
}

// Connect fetches one pending list and dispatches every item before returning.
// A result's ACK is pruned only by a strictly later list. Workers deleted by
// failed Create or successful Remove still have durable outcomes to report.
func (h *Host) Connect(ctx context.Context, capabilities teamup.HostCapabilityReport) error {
	if err := h.room.PutHostReport(ctx, capabilities); err != nil {
		return err
	}
	if err := h.UpdateCapabilities(ctx, capabilities); err != nil {
		return err
	}
	return h.fetch(ctx, true)
}

// UpdateCapabilities delivers the last published ranges through each actor's
// mailbox. Newly reserved actors receive the same report before their command.
func (h *Host) UpdateCapabilities(ctx context.Context, report teamup.HostCapabilityReport) error {
	h.capabilities = make(map[string]teamup.AdapterCapabilities, len(report.Adapters))
	for _, item := range report.Adapters {
		if item.Autocompact != nil {
			r := *item.Autocompact
			item.Autocompact = &r
		}
		h.capabilities[item.Adapter] = item
	}
	for _, id := range h.memberIDs() {
		item := h.capabilities[h.actors[id].app.ID()]
		item.Adapter = h.actors[id].app.ID()
		receipt, err := h.actors[id].post(ctx, ActorEvent{CapabilityReport: &item})
		if err != nil {
			return err
		}
		h.receipts = append(h.receipts, receipt)
	}
	return nil
}
func (h *Host) Fetch(ctx context.Context) error { return h.fetch(ctx, false) }
func (h *Host) fetch(ctx context.Context, connected bool) error {
	// Drain prior deliveries before fetching another list. An earlier failed
	// attempt is evidence, not a reason to skip this connect's retry.
	if err := h.drain(ctx); err != nil {
		log.Printf("Host command failed: %v", err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	fetched := h.now().UTC().UnixMicro()
	commands, err := h.room.ListPendingHostCommands(ctx)
	if err != nil {
		return err
	}
	pending := map[string]bool{}
	removals := map[string]bool{}
	for _, c := range commands {
		pending[c.ID] = true
		if c.Kind == "remove" {
			removals[c.MemberID] = true
		}
	}
	// Existing operations get one reconnect attempt. New commands from this
	// list then run once; they do not get an immediate second attempt when a
	// room answer is lost during their first send.
	for _, id := range h.memberIDs() {
		receipt, err := h.actors[id].post(ctx, ActorEvent{Connected: connected, PendingList: &PendingList{FetchedAtUS: fetched, IDs: pending, RemoveKnown: removals[id]}})
		if err != nil {
			log.Printf("Host worker %s failed: %v", id, err)
			continue
		}
		h.receipts = append(h.receipts, receipt)
	}
	for _, c := range commands {
		if err := h.Dispatch(ctx, c); err != nil {
			log.Printf("Host command %s failed: %v", c.ID, err)
		}
	}
	if err := h.drain(ctx); err != nil {
		log.Printf("Host command failed: %v", err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	outcomes, err := h.store.loadAllOutcomes(ctx)
	if err != nil {
		return err
	}
	for _, o := range outcomes {
		if h.actors[o.MemberID] != nil {
			continue
		}
		if err := h.store.pruneOutcomes(ctx, o.MemberID, fetched, pending); err != nil {
			return err
		}
		if o.AckedAtUS == nil {
			_ = reportStoredOutcome(ctx, h.store, h.room, o, h.now)
		}
	}
	if err := h.collectRetired(ctx); err != nil {
		return err
	}
	return nil
}

// Event routes app, recovery and connector observations through the same
// channel as commands. Only the owning service event loop accesses the map.
func (h *Host) Event(ctx context.Context, member string, event ActorEvent) error {
	actor := h.actors[member]
	if actor == nil {
		return errors.New("event has no host worker actor")
	}
	receipt, err := actor.post(ctx, event)
	if err != nil {
		return err
	}
	h.receipts = append(h.receipts, receipt)
	return nil
}
func (h *Host) Heartbeat(ctx context.Context) error {
	if err := h.drain(ctx); err != nil {
		return err
	}
	for _, id := range h.memberIDs() {
		receipt, err := h.actors[id].post(ctx, ActorEvent{Heartbeat: true})
		if err != nil {
			return err
		}
		h.receipts = append(h.receipts, receipt)
	}
	err := h.drain(ctx)
	outcomes, e := h.store.loadAllOutcomes(ctx)
	if e != nil {
		return errors.Join(err, e)
	}
	for _, o := range outcomes {
		if h.actors[o.MemberID] == nil && o.AckedAtUS == nil {
			err = errors.Join(err, reportStoredOutcome(ctx, h.store, h.room, o, h.now))
		}
	}
	return err
}

func (h *Host) Startup(ctx context.Context, purpose, policy string, serverStartedAtUS int64) error {
	for _, id := range h.bootMembers {
		// Connect may already have retired a dismissed worker.
		if h.actors[id] == nil {
			continue
		}
		if err := h.Event(ctx, id, ActorEvent{Startup: &Startup{Purpose: purpose, RestartPolicy: policy, ServerStartedAtUS: serverStartedAtUS}}); err != nil {
			return err
		}
	}
	return h.drain(ctx)
}

// ErrUnknownMember distinguishes an absent actor from a failed actor request.
var ErrUnknownMember = errors.New("unknown_member")

// Link is called by the managed-link listener. The actor validates each landing
// again, so a link authenticated before Clear cannot write into a new launch.
func (h *Host) Link(ctx context.Context, member string, event ActorEvent) (ActorView, error) {
	h.registryMu.RLock()
	a := h.actors[member]
	h.registryMu.RUnlock()
	if a == nil {
		return ActorView{}, ErrUnknownMember
	}
	return a.Handle(ctx, event)
}
func (h *Host) flush(ctx context.Context) error {
	var failures []error
	for len(h.receipts) > 0 {
		select {
		case <-ctx.Done():
			return errors.Join(append(failures, ctx.Err())...)
		case r := <-h.receipts[0]:
			h.receipts = h.receipts[1:]
			if r.err != nil {
				failures = append(failures, r.err)
			}
		}
	}
	return errors.Join(failures...)
}

// Terminal actors live only as long as their durable outcomes. This prevents
// a long-lived host accumulating one goroutine per historical removed worker.
func (h *Host) collectRetired(ctx context.Context) error {
	// An asynchronous reserved actor may not have inserted its first journal
	// transaction yet. Only inspect retirement after all dispatched events
	// have receipts, so an absent row cannot mean an unstarted Create.
	if len(h.receipts) > 0 {
		return nil
	}
	for _, id := range h.memberIDs() {
		if _, err := h.store.loadWorker(ctx, id); err == nil {
			continue
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		outcomes, err := h.store.loadOutcomes(ctx, id)
		if err != nil {
			return err
		}
		if len(outcomes) == 0 {
			h.actors[id].Close()
			h.registryMu.Lock()
			delete(h.actors, id)
			h.registryMu.Unlock()
		}
	}
	return nil
}
func (h *Host) memberIDs() []string {
	ids := make([]string, 0, len(h.actors))
	for id := range h.actors {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
func (h *Host) Close() {
	for _, id := range h.memberIDs() {
		h.actors[id].Close()
	}
}

// post appends to the actor's transport mailbox without waiting for native I/O. The
// host retains and drains the buffered receipt; asynchronous errors are never
// dropped. Across different workers, all posts precede the receipt drain.
func (a *Actor) post(ctx context.Context, event ActorEvent) (<-chan actorReply, error) {
	event = cloneActorEvent(event)
	receipt := make(chan actorReply, 1)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-a.done:
		return nil, errors.New("worker actor is closed")
	default:
	}
	a.inboxMu.Lock()
	a.inbox = append(a.inbox, actorInput{event: event, reply: receipt})
	a.inboxMu.Unlock()
	a.signalInput()
	return receipt, nil
}

// Successful turns notify peers through their mailboxes, without waiting on
// another actor from inside the source actor's serialized event handler.
func (h *Host) registerAccountResume(ctx context.Context, a *Actor, member, app string) {
	_, _ = a.post(ctx, ActorEvent{accountFree: func() {
		h.registryMu.RLock()
		defer h.registryMu.RUnlock()
		for id, peer := range h.actors {
			if id != member && peer.app.ID() == app {
				_, _ = peer.post(context.Background(), ActorEvent{LimitResume: true})
			}
		}
	}})
}
