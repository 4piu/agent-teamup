//go:build !windows

// Unix-socket fixture; the Windows transport is AT-526.
package managedlink

import (
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"
)

func TestReviewerDelivtraceConnectorReasonPrivacy(t *testing.T) {
	room, _ := landTraced(t, func(c *net.UnixConn, enc *json.Encoder, d *json.Decoder, id string) {
		_ = enc.Encode(map[string]any{"type": "land_dropped", "request_id": id, "reason": "provider error at /outside/project/private-transcript: token=PRIVATE_SENTINEL\nforged trace row"})
		time.Sleep(20 * time.Millisecond)
	})
	got := strings.Join(room.got(), "\n")
	if strings.Contains(got, "PRIVATE_SENTINEL") || strings.Contains(got, "/outside/project") || strings.Contains(got, "\nforged") {
		t.Fatalf("untrusted host content in trace:\n%s", got)
	}
}

func TestReviewerDelivtraceOrdinaryEOFReason(t *testing.T) {
	room, _ := landTraced(t, func(c *net.UnixConn, enc *json.Encoder, d *json.Decoder, id string) { _ = c.Close() })
	got := strings.Join(room.got(), "\n")
	if !strings.Contains(got, ": the host closed the link") || strings.Contains(got, "the host sent an invalid frame") {
		t.Fatalf("normal EOF after a queued frame was misclassified:\n%s", got)
	}
}
