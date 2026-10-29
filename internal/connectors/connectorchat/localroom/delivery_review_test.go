package localroom

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

type deliveryReviewTransport func(*http.Request) (*http.Response, error)

func (fn deliveryReviewTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestDeliveryCoalescedHintRefreshesSummaryBeforeInterval(t *testing.T) {
	for _, kind := range []string{"hint", "reset"} {
		t.Run(kind, func(t *testing.T) {
			f := newActorFixture(t)
			f.room.delivery = f.actor
			base := f.room.session.client.Transport
			reads := 0
			f.room.session.client.Transport = deliveryReviewTransport(func(r *http.Request) (*http.Response, error) {
				response, err := base.RoundTrip(r)
				if r.URL.Path == "/v1/members/own/messages:summary" {
					reads++
					if reads == 1 {
						// The HTTP response already describes the empty mailbox. A
						// state wake occupies the slot before fresh urgent mail arrives.
						f.room.DeliveryChanged()
						f.add("urgent", 40)
						f.room.notifyDelivery(kind)
					}
				}
				return response, err
			})
			f.actor.step(f.room.ctx, f.now)
			if f.actor.summary.Count != 0 || reads != 1 || !f.actor.nextCheck.After(f.now) {
				t.Fatal("fixture did not retain the stale summary before the interval")
			}
			wake := <-f.actor.events
			if wake.kind != "state" {
				t.Fatalf("slot holds %q", wake.kind)
			}
			f.actor.handle(f.room.ctx, wake)
			f.pump()
			if reads < 2 || f.port.submissions != 1 || f.actor.record.DeliveredThrough != 1 {
				t.Fatalf("coalesced %s lost: reads=%d submissions=%d record=%+v", kind, reads, f.port.submissions, f.actor.record)
			}
		})
	}
}

func TestDeliveryActorIgnoresOldGenerationNativeAndLookupResults(t *testing.T) {
	for _, kind := range []string{"native", "lookup"} {
		for _, outcome := range []DeliveryOutcome{DeliveryAccepted, DeliveryRefused, DeliveryUncertain} {
			t.Run(kind+"/"+string(outcome), func(t *testing.T) {
				f, _ := pendingRebuildFixture(t)
				old := f.actor.generation
				f.room.mu.Lock()
				f.room.session.generation++
				f.room.mu.Unlock()
				f.newActor()
				if !f.actor.load(f.room.ctx) {
					t.Fatal("new generation could not adopt durable batch")
				}
				f.actor.nativeActive = true
				before, _ := connectorchat.EncodeDeliveryRecord(f.actor.record)
				revision := f.actor.revision
				requests := 0
				base := f.room.session.client.Transport
				f.room.session.client.Transport = deliveryReviewTransport(func(r *http.Request) (*http.Response, error) {
					requests++
					return base.RoundTrip(r)
				})
				f.actor.handle(f.room.ctx, deliveryEvent{kind: kind, id: f.actor.record.Batch.ID, generation: old, result: DeliveryResult{Outcome: outcome}})
				after, _ := connectorchat.EncodeDeliveryRecord(f.actor.record)
				if !bytes.Equal(before, after) || f.actor.revision != revision || requests != 0 || !f.actor.nativeActive {
					t.Fatalf("old result affected current batch: requests=%d record=%+v", requests, f.actor.record)
				}
			})
		}
	}
}

type generationChangingPort struct {
	DeliveryPort
	change func()
}

func (p generationChangingPort) State() DeliveryAppState { p.change(); return p.DeliveryPort.State() }

func TestDeliveryActorDoesNotSubmitIfGenerationChangesBeforeHandover(t *testing.T) {
	f, _ := pendingRebuildFixture(t)
	f.actor.port = generationChangingPort{DeliveryPort: f.port, change: func() {
		f.room.mu.Lock()
		f.room.session.generation++
		f.room.mu.Unlock()
	}}
	before, _ := connectorchat.EncodeDeliveryRecord(f.actor.record)
	f.actor.native(context.Background(), false, f.port.prompts[0])
	f.actor.workers.Wait()
	if f.port.submissions != 1 {
		t.Fatalf("stale generation submitted: %d", f.port.submissions)
	}
	event := <-f.actor.events
	if event.result.Outcome != DeliveryUncertain {
		t.Fatal(event.result)
	}
	f.actor.handle(f.room.ctx, event)
	after, _ := connectorchat.EncodeDeliveryRecord(f.actor.record)
	if !bytes.Equal(before, after) || f.actor.record.DeliveredThrough != 0 || len(f.actor.record.SeenPending) != 0 {
		t.Fatalf("stale generation advanced or sent Seen: %+v", f.actor.record)
	}
}
