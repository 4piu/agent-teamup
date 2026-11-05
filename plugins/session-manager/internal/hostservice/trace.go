package hostservice

import (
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
// `<project>/.teamup/logs/plugins/teamup.session-manager.trace`. It carries no
// message or prompt text, and a failed write is dropped (T-5).
type deliveryTrace struct {
	writer *logrotate.Writer
	log    func(string, ...any)
	mu     sync.Mutex
	warned time.Time
	// landings maps a land frame's request to its batch while it is in flight.
	landings sync.Map // member + "/" + request id -> landing
	apps     sync.Map // member id -> app name
}

type landing struct{ batch, app string }

func newDeliveryTrace(workspace string) *deliveryTrace {
	t := &deliveryTrace{log: log.Printf}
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
	t.landings.Store(member+"/"+request, landing{batch, name})
	t.line(member, "land %s received", batch)
}

// handedOver records the adapter's answer to the landing (sent or refused).
func (t *deliveryTrace) handedOver(member, request string, err error) {
	v, ok := t.landings.Load(member + "/" + request)
	if !ok {
		return
	}
	l := v.(landing)
	if err != nil {
		t.landings.Delete(member + "/" + request)
		t.line(member, "prompt %s refused by %s: %s", l.batch, l.app, err.Error())
		return
	}
	t.line(member, "prompt %s sent to %s", l.batch, l.app)
}

// settled records the native signal that ends a queued landing.
func (t *deliveryTrace) settled(member, request string, started bool, reason string) {
	v, ok := t.landings.LoadAndDelete(member + "/" + request)
	if !ok {
		return
	}
	l := v.(landing)
	if started {
		t.line(member, "turn started for %s", l.batch)
		return
	}
	t.line(member, "land_dropped %s: %s", l.batch, reason)
}
