//go:build !windows

// Unix-socket fixture; the Windows transport is AT-526.
package managedlink

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

type traceRoom struct {
	managedMemberRoom
	mu    sync.Mutex
	lines []string
}

func (r *traceRoom) Trace(s string) { r.mu.Lock(); r.lines = append(r.lines, s); r.mu.Unlock() }
func (r *traceRoom) got() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.lines...)
}

func landTraced(t *testing.T, after func(c *net.UnixConn, enc *json.Encoder, d *json.Decoder, id string)) (*traceRoom, localroom.DeliveryResult) {
	t.Helper()
	link, err := Open(context.Background(), takeInServer(t, after))
	if err != nil {
		t.Fatal(err)
	}
	room := &traceRoom{}
	link.Port(room, "unit", "Example")
	result := link.land(context.Background(), connectorchat.Prompt{BatchID: "bat_one", Text: "mail"}, true, "Example")
	link.Close()
	return room, result
}

// T-2 (connector half): a normal landing leaves link, land, receipt and start
// rows, with one batch ID, in order (the acceptance row is the actor's).
func TestManagedLinkTracesALandingFromLinkUpToStart(t *testing.T) {
	room, result := landTraced(t, func(c *net.UnixConn, enc *json.Encoder, d *json.Decoder, id string) {
		_ = enc.Encode(map[string]any{"type": "land_started", "request_id": id})
		time.Sleep(100 * time.Millisecond)
	})
	if result.Outcome != localroom.DeliveryAccepted {
		t.Fatal(result)
	}
	got := room.got()
	checks := []string{"link up managed-link-", "land bat_one attempt 1, ", " bytes, urgent", "land_result bat_one queued", "link down managed-link-"}
	joined := strings.Join(got, "\n")
	last := -1
	for _, c := range checks {
		i := strings.Index(joined, c)
		if i < 0 || i < last {
			t.Fatalf("%q missing or out of order in:\n%s", c, joined)
		}
		last = i
	}
	if strings.Contains(joined, "mail") && strings.Contains(joined, "Text") {
		t.Fatalf("content in trace:\n%s", joined)
	}
}

// T-2: a drop and a lost link each leave a land_dropped row for the batch.
func TestManagedLinkTracesADropAndALostLink(t *testing.T) {
	room, _ := landTraced(t, func(c *net.UnixConn, enc *json.Encoder, d *json.Decoder, id string) {
		_ = enc.Encode(map[string]any{"type": "land_dropped", "request_id": id, "reason": "The app gave a reason."})
		time.Sleep(100 * time.Millisecond)
	})
	if !contains(room.got(), "land_dropped bat_one: reason not recorded") {
		t.Fatalf("drop: %q", room.got())
	}
	room, _ = landTraced(t, func(c *net.UnixConn, enc *json.Encoder, d *json.Decoder, id string) { c.Close() })
	got := room.got()
	if !contains(got, "land_dropped bat_one: the link closed before the message was taken in") ||
		!contains(got, "link down managed-link-") {
		t.Fatalf("lost link: %q", got)
	}
}

func contains(lines []string, prefix string) bool {
	for _, l := range lines {
		if strings.Contains(l, prefix) {
			return true
		}
	}
	return false
}
