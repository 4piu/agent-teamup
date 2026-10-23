//go:build acceptance

package at185

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Hold the successful real response through the namespace relay. This changes
// timing only; it is not a barrier after the final delivery-fence read.
func (r *room) holdFirstInboxResponse() (<-chan string, func(), *atomic.Int32) {
	p := r.faultProxy()
	gate := p.hold("*/inbox", false)
	return gate.served, gate.open, &p.reads
}

func TestArrivalAfterReadSnapshotRemainsDiscoverable(t *testing.T) {
	r := newRoom(t)
	arrived, release, reads := r.holdFirstInboxResponse()
	h := r.join("18500014-0000-4000-8000-000000000014", true)
	const firstBody = "AT185_SNAPSHOT first complete task"
	first := r.send(h.member, firstBody, "urgent")
	select {
	case page := <-arrived:
		containsAll(t, page, first, firstBody)
		t.Log("real inbox response fully captured before later arrival")
	case <-time.After(10 * time.Second):
		t.Fatal("preparation did not reach the controlled real-response barrier")
	}
	const laterBody = "AT185_SNAPSHOT later arrival stays independent"
	later := r.send(h.member, laterBody, "low")
	release()
	wake := h.wake()
	containsAll(t, wake, first, firstBody)
	if strings.Contains(wake, later) || strings.Contains(wake, laterBody) {
		t.Fatalf("wake mixed an arrival after its one-read snapshot: %s", wake)
	}
	stillUnread(t, r, h, first, later)
	h.quiet()
	if n := reads.Load(); n != 1 {
		t.Fatalf("one preparation performed %d inbox requests", n)
	}
	h.ack(first)
	const triggerBody = "AT185_SNAPSHOT later discovery trigger"
	trigger := r.send(h.member, triggerBody, "urgent")
	containsAll(t, h.wake(), later, laterBody, trigger, triggerBody)
	stillUnread(t, r, h, later, trigger)
	h.ack(later, trigger)
}
