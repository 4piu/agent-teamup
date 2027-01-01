package localroom

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

type waitingOfferPort struct {
	*actorPort
	started  chan string
	result   chan DeliveryResult
	register <-chan struct{}
	calls    []string
}

func (p *waitingOfferPort) Submit(ctx context.Context, prompt connectorchat.Prompt, urgent bool) DeliveryResult {
	if p.started != nil {
		p.started <- prompt.BatchID
		if p.register != nil {
			select {
			case <-p.register:
			case <-ctx.Done():
				return DeliveryResult{Outcome: DeliveryRefused, Err: ctx.Err()}
			}
			if reads, ok := ctx.(interface{ ReadBeforeOffer() bool }); ok && reads.ReadBeforeOffer() {
				return DeliveryResult{Outcome: DeliveryRefused, Err: ErrWithdrawn}
			}
			return p.actorPort.Submit(ctx, prompt, urgent)
		}
		select {
		case result := <-p.result:
			return result
		case <-ctx.Done():
			return DeliveryResult{Outcome: DeliveryRefused, Err: ctx.Err()}
		}
	}
	return p.actorPort.Submit(ctx, prompt, urgent)
}

func (p *waitingOfferPort) Withdraw(id string) bool {
	p.calls = append(p.calls, id)
	if p.register != nil {
		return false // Registration is gated while the actor handles the read.
	}
	p.result <- DeliveryResult{Outcome: DeliveryRefused, Err: ErrWithdrawn}
	return true
}

func TestDeliveryActorWithdrawsWaitingOfferAfterWholeReads(t *testing.T) {
	for _, tc := range []struct {
		name               string
		reads              []int
		wantShown          int
		beforeRegistration bool
	}{
		{name: "partly read", reads: []int{11}, wantShown: 12},
		{name: "read at through", reads: []int{12}, wantShown: 11},
		{name: "fully read", reads: []int{11, 12}},
		{name: "later read leaves offer waiting", reads: []int{13, 11}, wantShown: 12},
		{name: "read before offer registration", reads: []int{11}, wantShown: 12, beforeRegistration: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newActorFixture(t)
			for i := 0; i < 10; i++ {
				f.add("urgent", 40)
			}
			f.pump()
			if f.actor.record.DeliveredThrough != 10 {
				t.Fatalf("fixture delivered through %d, want 10", f.actor.record.DeliveredThrough)
			}

			p := &waitingOfferPort{actorPort: f.port, started: make(chan string, 1), result: make(chan DeliveryResult, 1)}
			registration := make(chan struct{})
			if tc.beforeRegistration {
				p.register = registration
			}
			f.actor.port = p
			f.add("urgent", 40)
			f.add("normal", 40)
			f.actor.step(f.room.ctx, f.now)
			batch := f.actor.record.Batch
			if batch == nil || batch.Through != 12 || !slices.Equal(batch.Shown, []string{actorTestID(11), actorTestID(12)}) {
				t.Fatalf("unexpected original batch: %+v", batch)
			}
			select {
			case id := <-p.started:
				if id != batch.ID {
					t.Fatalf("offer ID = %s, want %s", id, batch.ID)
				}
			case <-time.After(time.Second):
				t.Fatal("Submit did not start")
			}
			var trace []string
			f.actor.trace = func(line string) { trace = append(trace, line) }
			read := func(sequences ...int) {
				var items []connectorchat.ReadAheadItem
				for _, sequence := range sequences {
					id := actorTestID(sequence)
					f.backend.mu.Lock()
					f.backend.allowedSeen[id] = true
					f.backend.mu.Unlock()
					items = append(items, connectorchat.ReadAheadItem{ID: id, Sequence: int64(sequence), Urgent: sequence == 11})
				}
				f.actor.handle(f.room.ctx, deliveryEvent{kind: "read", items: items})
			}
			reads := tc.reads
			if reads[0] == 13 {
				f.add("normal", 40)
				read(13)
				if len(p.calls) != 0 {
					t.Fatalf("reading beyond through withdrew %v", p.calls)
				}
				// A read inside the same batch proves the port can receive
				// the request observed to be absent above.
				reads = reads[1:]
			}
			read(reads...)
			if !slices.Equal(p.calls, []string{batch.ID}) {
				t.Fatalf("withdraw calls = %v, want [%s]", p.calls, batch.ID)
			}
			if tc.beforeRegistration {
				close(registration)
			}
			select {
			case result := <-f.actor.events:
				if result.result.Outcome != DeliveryRefused || result.result.Err != ErrWithdrawn {
					t.Fatalf("stale waiting Submit completed as %+v", result.result)
				}
				f.actor.handle(f.room.ctx, result)
			case <-time.After(time.Second):
				t.Fatal("withdrawn Submit did not complete")
			}
			r := f.actor.record
			if r.Batch != nil || r.DeliveredThrough != 10 || len(r.SeenPending) != 0 {
				t.Fatalf("withdrawal advanced delivery or queued Seen: %+v", r)
			}
			line := "Withdrew the waiting delivery " + batch.ID + ": the agent read its messages first."
			if !slices.Contains(trace, line) || len(f.room.DeliveryDiagnostics()) != 0 || len(f.logs) != 0 {
				t.Fatalf("withdrawal should be traced without diagnostics: trace %v, diagnostics %v, log %v", trace, f.room.DeliveryDiagnostics(), f.logs)
			}

			p.started = nil
			submissions := f.port.submissions
			f.advance(time.Second)
			f.actor.step(f.room.ctx, f.now) // Finish the refusal evaluation.
			f.actor.step(f.room.ctx, f.now) // Replan at the next due evaluation.
			if tc.wantShown != 0 {
				next := f.actor.record.Batch
				if next == nil || !slices.Equal(next.Shown, []string{actorTestID(tc.wantShown)}) || f.actor.record.DeliveredThrough != 10 {
					t.Fatalf("replacement batch = %+v, through = %d, want message %d pending", next, f.actor.record.DeliveredThrough, tc.wantShown)
				}
			}
			f.pump()
			r = f.actor.record
			if tc.wantShown != 0 {
				if f.port.submissions != submissions+1 {
					t.Fatalf("replacement submissions = %d, want 1", f.port.submissions-submissions)
				}
			} else if f.port.submissions != submissions {
				t.Fatal("fully read mail landed a second time")
			}
			wantThrough := int64(12)
			if tc.reads[0] == 13 {
				wantThrough = 13
			}
			if r.DeliveredThrough != wantThrough || r.Batch != nil || len(r.ReadAhead) != 0 {
				t.Fatalf("unexpected replanned result: %+v", r)
			}
		})
	}
}
