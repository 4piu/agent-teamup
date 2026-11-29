package hostservice

import (
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/logrotate"
)

// traceMaxBytes is the host trace file's documented bound (host.md §8): one old
// file is kept.
const traceMaxBytes = 1 << 20

// traceWarningEvery is the least time between "couldn't write" diagnostics.
const traceWarningEvery = time.Hour

// deliveryTrace is the host's record of each hand-over to an app, in
// `<project>/.teamup/logs/plugins/teamup.session-manager.trace`. Limited turns additionally record bounded native stream frames (L-11);
// a failed write is dropped (T-5).
type deliveryTrace struct {
	writer        *logrotate.Writer
	log           func(string, ...any)
	mu            sync.Mutex
	warned        time.Time
	usageFailures map[usageFailureKey]time.Time
	// landings maps a land frame's request to its batch while it is in flight.
	landMu   sync.Mutex
	landings map[string]*landing      // member + "/" + request id
	apps     sync.Map                 // member id -> app name
	started  map[string][]startedTurn // member -> turns that took a landing and haven't ended; guarded by landMu
}

// startedTurn is a turn that took a landing and hasn't ended.
type startedTurn struct{ key, batch string }

// landing is one frame's rows so far. A native settlement can arrive before
// the managed-link handler records the hand-over; it waits, so the rows stay
// in causal order (T-2).
type landing struct {
	batch, app string
	sent       bool
	settle     *settlement
}

type settlement struct {
	started bool
	reason  string
}

func newDeliveryTrace(workspace string) *deliveryTrace {
	t := &deliveryTrace{log: log.Printf, landings: map[string]*landing{}, started: map[string][]startedTurn{}}
	path := filepath.Join(workspace, ".teamup", "logs", "plugins", "teamup.session-manager.trace")
	t.writer = logrotate.New(path, func() logrotate.Policy { return logrotate.Policy{MaxBytes: traceMaxBytes, Keep: 1} }, traceWarnings{t, path})
	return t
}

func (t *deliveryTrace) close() { _ = t.writer.Close() }

// line writes `<time> <member_id> <text>`.
func (t *deliveryTrace) line(member, format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	t.writer.Write([]byte(clock().UTC().Format("2006-01-02T15:04:05.000Z") + " " + member + " " + text + "\n"))
}

type usageFailureKey struct {
	member, app, detail string
}

func (t *deliveryTrace) usageFailure(member, app string, err error) {
	key := usageFailureKey{member: member, app: app, detail: err.Error()}
	now := clock()
	t.mu.Lock()
	if t.usageFailures == nil {
		t.usageFailures = make(map[usageFailureKey]time.Time)
	}
	for k, at := range t.usageFailures {
		if now.Sub(at) >= time.Hour {
			delete(t.usageFailures, k)
		}
	}
	_, seen := t.usageFailures[key]
	if !seen {
		t.usageFailures[key] = now
	}
	t.mu.Unlock()
	if !seen {
		t.line(member, "usage_read_failed %s: %q", app, key.detail)
	}
}

type traceWarnings struct {
	trace *deliveryTrace
	path  string
}

func (w traceWarnings) Write(data []byte) (int, error) {
	t := w.trace
	t.mu.Lock()
	skip := !t.warned.IsZero() && time.Since(t.warned) < traceWarningEvery
	if !skip {
		t.warned = time.Now()
	}
	t.mu.Unlock()
	if !skip {
		reason := strings.TrimSuffix(strings.TrimSpace(string(data)), ".")
		reason = strings.TrimPrefix(reason, "Couldn't write "+w.path+": ")
		t.log("Couldn't write the delivery trace: %s.", strings.ReplaceAll(reason, filepath.Dir(w.path), "the log folder"))
	}
	return len(data), nil
}

func (t *deliveryTrace) received(member, request, batch string) {
	app, _ := t.apps.Load(member)
	name, _ := app.(string)
	t.landMu.Lock()
	defer t.landMu.Unlock()
	t.landings[member+"/"+request] = &landing{batch: batch, app: name}
	t.line(member, "land %s received", batch)
}

// handedOver records the adapter's answer to the landing (sent or refused).
func (t *deliveryTrace) handedOver(member, request string, err error) {
	t.landMu.Lock()
	defer t.landMu.Unlock()
	key := member + "/" + request
	l := t.landings[key]
	if l == nil {
		return
	}
	if err != nil {
		delete(t.landings, key)
		t.line(member, "prompt %s refused by %s: %s", l.batch, l.app, logrotate.TraceText(err.Error()))
		return
	}
	l.sent = true
	t.line(member, "prompt %s sent to %s", l.batch, l.app)
	if l.settle != nil {
		t.settleLocked(member, key, l, *l.settle)
	}
}

// settled records the native signal that ends a queued landing.
func (t *deliveryTrace) settled(member, request string, started bool, reason string) {
	t.landMu.Lock()
	defer t.landMu.Unlock()
	key := member + "/" + request
	l := t.landings[key]
	if l == nil {
		return
	}
	if !l.sent {
		l.settle = &settlement{started, reason}
		return
	}
	t.settleLocked(member, key, l, settlement{started, reason})
}

func (t *deliveryTrace) settleLocked(member, key string, l *landing, s settlement) {
	delete(t.landings, key)
	if s.started {
		t.line(member, "turn started for %s", l.batch)
		if turns := t.started[member]; len(turns) >= 16 {
			t.started[member] = turns[1:]
		}
		t.started[member] = append(t.started[member], startedTurn{key: key, batch: l.batch})
		return
	}
	t.line(member, "land_dropped %s: %s", l.batch, logrotate.TraceText(s.reason))
}

func (t *deliveryTrace) limited(member, request string, frames []json.RawMessage) {
	// JSON encoding keeps frame bytes recoverable and each trace record on one
	// line, including a native frame containing escaped control characters.
	for _, frame := range frames {
		raw, err := json.Marshal(struct {
			Request string `json:"request_id"`
			Frame   string `json:"frame"`
		}{request, string(frame)})
		if err == nil {
			t.line(member, "limited_turn %s", raw)
		}
	}
}

// turnNote records a diagnostic independently of the turn's lifecycle outcome.
func (t *deliveryTrace) turnNote(member, request, note string) {
	if note == "" {
		return
	}
	raw, err := json.Marshal(struct {
		Request string `json:"request_id"`
		Note    string `json:"note"`
	}{request, note})
	if err == nil {
		t.line(member, "turn_note %s", raw)
	}
}

// turnEnded records how the turn that took a landing ended (TF-5). An app
// that doesn't name the request ends its oldest started turn.
func (t *deliveryTrace) turnEnded(member, request, outcome string) {
	t.landMu.Lock()
	defer t.landMu.Unlock()
	turns := t.started[member]
	for i, turn := range turns {
		if request == "" || turn.key == member+"/"+request {
			t.started[member] = append(turns[:i:i], turns[i+1:]...)
			t.line(member, "turn ended for %s: %s", turn.batch, outcome)
			return
		}
	}
}
