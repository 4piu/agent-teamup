package worker

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// Host is the service event loop's actor registry. Its owner calls Dispatch,
// Connect and Heartbeat serially; worker state is exclusively inside Actors.
// Native work on one actor never holds a registry lock or another actor's
// channel. The executable adopts this replacement in step 1c (S10).
type Host struct {
	receipts  []<-chan actorReply
	store     *HostStore
	room      HostConnection
	actors    map[string]*Actor
	makeActor func(context.Context, WorkerRecord) (*Actor, error)
	reserve   func(context.Context, teamup.HostCommand) (WorkerRecord, error)
	now       func() time.Time
}
type HostConnection interface {
	HostRoom
	ListPendingHostCommands(context.Context) ([]teamup.HostCommand, error)
	PutHostReport(context.Context, teamup.HostCapabilityReport) error
}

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
		a, err := makeActor(ctx, w)
		if err != nil {
			h.Close()
			return nil, err
		}
		h.actors[w.MemberID] = a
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
			return errors.New("command has no host worker record")
		}
		w, err := h.reserve(ctx, c)
		if err != nil {
			return err
		}
		if w.MemberID != c.MemberID {
			return errors.New("reserved worker does not match command")
		}
		a, err := h.makeActor(ctx, w)
		if err != nil {
			return err
		}
		h.actors[w.MemberID] = a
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
	// Drain prior deliveries before fetching another list. An earlier failed
	// attempt is evidence, not a reason to skip this connect's retry.
	prior := h.flush(ctx)
	if ctx.Err() != nil {
		return errors.Join(prior, ctx.Err())
	}
	fetched := h.now().UTC().UnixMicro()
	commands, err := h.room.ListPendingHostCommands(ctx)
	if err != nil {
		return errors.Join(prior, err)
	}
	pending := map[string]bool{}
	for _, c := range commands {
		pending[c.ID] = true
	}
	// Existing operations get one reconnect attempt. New commands from this
	// list then run once; they do not get an immediate second attempt when a
	// room answer is lost during their first send.
	for _, id := range h.memberIDs() {
		receipt, err := h.actors[id].post(ctx, ActorEvent{Connected: true, PendingList: &PendingList{FetchedAtUS: fetched, IDs: pending}})
		if err != nil {
			return errors.Join(prior, err)
		}
		h.receipts = append(h.receipts, receipt)
	}
	for _, c := range commands {
		if err := h.Dispatch(ctx, c); err != nil {
			return errors.Join(prior, err)
		}
	}
	current := h.flush(ctx)
	if ctx.Err() != nil {
		return errors.Join(prior, current, ctx.Err())
	}
	outcomes, err := h.store.loadAllOutcomes(ctx)
	if err != nil {
		return errors.Join(prior, current, err)
	}
	for _, o := range outcomes {
		if h.actors[o.MemberID] != nil {
			continue
		}
		if err := h.store.pruneOutcomes(ctx, o.MemberID, fetched, pending); err != nil {
			return errors.Join(prior, current, err)
		}
		if o.AckedAtUS == nil {
			_ = reportStoredOutcome(ctx, h.store, h.room, o, h.now)
		}
	}
	if err := h.collectRetired(ctx); err != nil {
		return errors.Join(prior, current, err)
	}
	return errors.Join(prior, current, h.room.PutHostReport(ctx, capabilities))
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
	if err := h.flush(ctx); err != nil {
		return err
	}
	for _, id := range h.memberIDs() {
		receipt, err := h.actors[id].post(ctx, ActorEvent{Heartbeat: true})
		if err != nil {
			return err
		}
		h.receipts = append(h.receipts, receipt)
	}
	return h.flush(ctx)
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
			delete(h.actors, id)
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

// post waits only until this event reaches the actor's single channel. The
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
	case a.input <- actorInput{event: event, reply: receipt}:
		return receipt, nil
	}
}
