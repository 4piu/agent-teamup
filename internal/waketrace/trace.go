// Package waketrace writes optional, observational wake diagnostics. It never
// changes mailbox state or acknowledges native or model work.
package waketrace

import (
	"encoding/json"
	"io"
	"os"
	"time"
)

// Record intentionally has no free-form content, labels, arguments, or errors.
// Callers supply validated identities and fixed control-plane classifications.
// Counts describe the received/emitted hint, not a later mailbox observation.
type Record struct {
	Time           string `json:"time"`
	Component      string `json:"component"`
	Stage          string `json:"stage"`
	MemberID       string `json:"member_id,omitempty"`
	SessionID      string `json:"session_id,omitempty"`
	NativeThread   string `json:"native_thread,omitempty"`
	Generation     uint64 `json:"generation,omitempty"`
	Kind           string `json:"kind,omitempty"`
	Reason         string `json:"reason,omitempty"`
	UnreadTotal    int64  `json:"hint_unread_total,omitempty"`
	UnreadPriority int64  `json:"hint_unread_priority,omitempty"`
	Outcome        string `json:"outcome,omitempty"`
}

// Emit writes one JSON line only when explicitly enabled. The caller owns
// decision frequency: no repeated polling records. The stderr consumer owns
// retention; this package adds no file, buffering, goroutine, or retry.
//
// Decision: opt-in fixed-shape transition traces. Serves: distinguish server
// coalescing from connector deferral/drop in a missing-wake investigation.
// Evidence: a lost normal wake could not be attributed because neither leg
// recorded its decisions. Alternatives: always log (noise), or add a public
// diagnostics API/table (more surface). Cost: stderr output while enabled;
// observations are not delivery/read proof and cannot reconstruct past events.
func Emit(record Record) {
	if os.Getenv("TEAMUP_WAKE_TRACE") != "1" {
		return
	}
	write(os.Stderr, record)
}

func write(writer io.Writer, record Record) {
	record.Time = time.Now().UTC().Format(time.RFC3339Nano)
	data, err := json.Marshal(record)
	if err != nil {
		return
	}
	// A diagnostic failure never changes the decision it describes.
	_, _ = writer.Write(append(data, '\n'))
}
