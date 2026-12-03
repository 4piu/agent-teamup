package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

const (
	rolloutTailWindow   = 4 << 20
	rolloutMaxLineBytes = 1 << 20
	rolloutReadChunk    = 64 << 10
	rolloutPollInterval = time.Second
	// rolloutSearchSpacing keeps searches for a missing rollout apart
	// (connector.md §4.1, R-1).
	rolloutSearchSpacing = 30 * time.Second
	// A larger backlog than this after a reader stall is rescanned from the
	// bounded tail instead of being read in one polling pass.
	rolloutMaxFollowBytes = 2 * rolloutTailWindow
)

var rolloutLifecycleTypes = [][]byte{[]byte(`"task_started"`), []byte(`"task_complete"`), []byte(`"turn_aborted"`)}

// rolloutObserver derives BYOC activity from the thread's native rollout, the
// only observed source that records every tested turn ending. It reads a
// bounded tail once, then follows appended bytes. Routing uses raw evidence;
// display retains the last observation, including a historical root start.
type rolloutObserver struct {
	locate          func() (string, error)
	lastSearch      time.Time
	publishRuntime  func(connectorchat.RuntimePatch) error
	publishLimit    func(localroom.LimitObservation)
	limitRefusalAt  time.Time
	runtimeError    func(error)
	runtimePending  connectorchat.RuntimePatch // temporary batch, cleared after each poll
	runtimeOverflow bool
	headerRead      int64
	headerInfo      os.FileInfo

	path     string
	info     os.FileInfo
	offset   int64
	partial  []byte
	skipping bool
	// skippedLifecycle records that a discarded oversized line may have been
	// a lifecycle record, so current turn state can no longer be trusted.
	skippedLifecycle bool
	carry            []byte

	open     map[string]*rolloutRecord // turn ID -> its start record
	roots    map[string]*rolloutRecord // root starts still referenced by open turns
	liveOpen map[string]bool           // open turns whose start was read after startup
	settled  bool                      // a known root turn's start and end were both seen
	live     bool                      // records are now being read as they are appended
	lastPoll time.Time
	status   nativeActivity
	read     int64 // bytes read, for bounding tests

	// overlayMu guards display, wait and publish: hook calls (approval waits,
	// connector.md §4.1) and polls run on different goroutines, and neither
	// may hold it across file or network work.
	overlayMu sync.Mutex
	display   nativeActivity
	wait      *pendingWait
	publish   bool // a hook changed display; the observer's loop publishes it
}

// pendingWait is an approval the person has not answered yet (CW-1).
type pendingWait struct {
	turnID string
	at     time.Time
}

type rolloutRecord struct {
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Payload   struct {
		Type            string           `json:"type"`
		TurnID          string           `json:"turn_id"`
		RootTurnID      string           `json:"root_turn_id"`
		Error           *json.RawMessage `json:"error"`
		TurnAttribution struct {
			Trigger string `json:"turn_trigger"`
		} `json:"turn_attribution"`
	} `json:"payload"`
}

func newRolloutObserver(subject string) *rolloutObserver {
	observer := &rolloutObserver{locate: func() (string, error) { return codexRolloutPath(subject) }}
	observer.reset()
	return observer
}

// poll refreshes the observation at most once per interval and reports
// whether the display publication changed. The returned status is raw routing
// evidence, never the retained display state.
func (observer *rolloutObserver) poll(now time.Time) (nativeActivity, bool) {
	if !observer.lastPoll.IsZero() && now.Sub(observer.lastPoll) < rolloutPollInterval {
		return observer.status, false
	}
	observer.lastPoll = now
	defer func() {
		observer.runtimePending = connectorchat.RuntimePatch{}
		observer.runtimeOverflow = false
	}()
	observer.overlayMu.Lock()
	previous := observer.display
	observer.overlayMu.Unlock()
	observer.status = observer.observe(now)
	candidate := observer.status
	if start := observer.busyRoot(); start != nil {
		candidate = busyActivity(start)
	}
	// Decision: retain display evidence independently of routing, and publish
	// a historical root start at its original time. Serves: last-known activity
	// survives reader loss without changing native wake gates. Evidence: a
	// malformed or missing rollout currently erases a dated observation.
	// Alternative: return retained state as routing evidence (can strand hints
	// or claim readiness). Cost: one display record and tracked root starts;
	// missed transitions remain visible at their original observation time.
	observer.overlayMu.Lock()
	// A pending approval wait keeps the display until a hook or a later
	// lifecycle record ends it (CW-4).
	if observer.wait == nil && (observer.display.ObservedAt == nil || candidate.ObservedAt != nil && candidate.ObservedAt.After(*observer.display.ObservedAt)) {
		observer.display = candidate
	}
	display := observer.display
	observer.overlayMu.Unlock()
	if !observer.runtimeOverflow && !observer.runtimePending.Empty() {
		if err := observer.publishRuntime(observer.runtimePending); err != nil && observer.runtimeError != nil {
			observer.runtimeError(err)
		}
	}
	return observer.status, !sameActivity(previous, display)
}

func (observer *rolloutObserver) observe(now time.Time) nativeActivity {
	// The path is found once and then followed. It is searched again only
	// when the followed file can't be read or is no longer the same file.
	if observer.lost() && (observer.lastSearch.IsZero() || now.Sub(observer.lastSearch) >= rolloutSearchSpacing) {
		observer.lastSearch = now
		if path, err := observer.locate(); err == nil && path != observer.path {
			// A newer or replacing rollout for the thread: start over with the
			// bounded tail scan of the new file.
			observer.path = path
			observer.reset()
		}
	}
	if observer.path == "" {
		return unknownActivity()
	}
	info, err := os.Stat(observer.path)
	if err != nil || !info.Mode().IsRegular() {
		observer.reset()
		return unknownActivity()
	}
	if observer.info == nil || !os.SameFile(observer.info, info) || info.Size() < observer.offset {
		if observer.info != nil && info.Size() < observer.offset {
			observer.headerInfo = nil
		}
		observer.reset()
		observer.info = info
		return observer.startup(info.Size())
	}
	observer.info = info
	return observer.follow(info.Size())
}

// lost reports that no rollout is followed, or the followed one is gone,
// unreadable or no longer the same file.
func (observer *rolloutObserver) lost() bool {
	if observer.path == "" {
		return true
	}
	info, err := os.Stat(observer.path)
	return err != nil || !info.Mode().IsRegular() || observer.info != nil && !os.SameFile(observer.info, info)
}

func (observer *rolloutObserver) reset() {
	observer.info, observer.offset, observer.partial, observer.skipping = nil, 0, nil, false
	observer.skippedLifecycle, observer.carry = false, nil
	observer.open, observer.roots = map[string]*rolloutRecord{}, map[string]*rolloutRecord{}
	observer.liveOpen, observer.settled, observer.live = map[string]bool{}, false, false
	observer.status = nativeActivity{}
}

// startup scans only the bounded tail. It claims idle only after observing a
// root turn both start and end with nothing left open; an empty or truncated
// history is not evidence of idleness, because a long turn's start can precede
// the window.
func (observer *rolloutObserver) startup(size int64) nativeActivity {
	observer.readRuntimeHeader()
	start := size - rolloutTailWindow
	if start < 0 {
		start = 0
	}
	observer.offset = start
	observer.skipping = start > 0 // Drop the partial first line of the window.
	last, err := observer.consume(size)
	if err != nil {
		observer.reset()
		return unknownActivity()
	}
	activity := observer.project(last)
	if observer.publishLimit != nil && last != nil && recordTime(last) != nil &&
		activity.Status == "idle" && last.Payload.Type == "task_complete" {
		recovery := codexLimitObservation(last)
		recovery.RecoveryOnly = true
		observer.publishLimit(recovery)
	}
	observer.live = true
	return activity
}

func (observer *rolloutObserver) follow(size int64) nativeActivity {
	if size == observer.offset {
		return observer.status
	}
	if size-observer.offset > rolloutMaxFollowBytes {
		info := observer.info
		observer.reset()
		observer.info = info
		return observer.startup(size)
	}
	last, err := observer.consume(size)
	if err != nil {
		observer.reset()
		return unknownActivity()
	}
	if last == nil && !observer.skippedLifecycle {
		return observer.status
	}
	return observer.project(last)
}

// project maps tracked lifecycle state to spec01 activity. Only a validated
// lifecycle record changes state; unrelated output never revives a turn.
func (observer *rolloutObserver) project(last *rolloutRecord) nativeActivity {
	if observer.skippedLifecycle {
		// A possibly-lifecycle line was discarded: forget turn state until a
		// root turn is again observed from start to end.
		observer.skippedLifecycle = false
		observer.open, observer.roots = map[string]*rolloutRecord{}, map[string]*rolloutRecord{}
		observer.liveOpen, observer.settled = map[string]bool{}, false
		return unknownActivity()
	}
	if last == nil {
		return unknownActivity()
	}
	if len(observer.open) > 0 {
		// History alone is never current work: busy needs a start read live.
		if len(observer.liveOpen) > 0 {
			return busyActivity(last)
		}
		return unknownActivity()
	}
	if !observer.settled {
		return unknownActivity()
	}
	if last.Payload.Error != nil && string(*last.Payload.Error) != "null" {
		return failedActivity(last)
	}
	return idleActivity(last)
}

// consume reads [offset, size) in bounded chunks and applies every complete
// lifecycle line. It returns the last lifecycle record applied.
func (observer *rolloutObserver) consume(size int64) (*rolloutRecord, error) {
	file, err := os.Open(observer.path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if _, err := file.Seek(observer.offset, io.SeekStart); err != nil {
		return nil, err
	}
	var last *rolloutRecord
	buffer := make([]byte, rolloutReadChunk)
	for observer.offset < size {
		want := size - observer.offset
		if want > int64(len(buffer)) {
			want = int64(len(buffer))
		}
		count, err := file.Read(buffer[:want])
		observer.offset += int64(count)
		observer.read += int64(count)
		chunk := buffer[:count]
		for len(chunk) > 0 {
			newline := bytes.IndexByte(chunk, '\n')
			if newline < 0 {
				observer.appendPartial(chunk)
				break
			}
			observer.appendPartial(chunk[:newline])
			chunk = chunk[newline+1:]
			line, skipped := observer.partial, observer.skipping
			observer.partial, observer.skipping, observer.carry = nil, false, nil
			if skipped {
				continue
			}
			observer.emitRuntime(line)
			record, err := parseRolloutLifecycle(line)
			if err != nil {
				observer.skippedLifecycle = true // Lost evidence, not a fatal read.
				continue
			}
			if record != nil {
				observer.rolloutEndsWait(record)
				if observer.apply(record) {
					last = record
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return last, nil
}

// appendPartial keeps at most one bounded line; longer lines are discarded,
// never buffered, because lifecycle records are small.
func (observer *rolloutObserver) appendPartial(data []byte) {
	if observer.skipping {
		observer.noteDiscarded(data)
		return
	}
	if len(observer.partial)+len(data) > rolloutMaxLineBytes {
		observer.noteDiscarded(observer.partial)
		observer.noteDiscarded(data)
		observer.partial, observer.skipping = nil, true
		return
	}
	observer.partial = append(observer.partial, data...)
}

// noteDiscarded scans discarded bytes, with a short carry across chunks, for a
// lifecycle type name. The window's dropped first line is included: it may be
// the missing record, which project then treats as lost evidence.
func (observer *rolloutObserver) noteDiscarded(data []byte) {
	if observer.skippedLifecycle || len(data) == 0 {
		return
	}
	window := append(observer.carry, data...)
	for _, kind := range rolloutLifecycleTypes {
		if bytes.Contains(window, kind) {
			observer.skippedLifecycle = true
			return
		}
	}
	keep := len(`"task_complete"`) - 1
	if len(window) > keep {
		window = window[len(window)-keep:]
	}
	observer.carry = append(observer.carry[:0], window...)
}

// rolloutEndsWait ends a pending approval wait when a lifecycle record of any
// turn is stamped strictly after the wait began (CW-3).
func (observer *rolloutObserver) rolloutEndsWait(record *rolloutRecord) {
	at := recordTime(record)
	observer.overlayMu.Lock()
	defer observer.overlayMu.Unlock()
	if observer.wait != nil && at != nil && at.After(observer.wait.at) {
		observer.wait = nil
	}
}

// hookEvent applies one Codex hook observation received at `at` (CW-1, CW-2).
// It only changes in-memory state; the observer's loop publishes the display.
func (observer *rolloutObserver) hookEvent(turnID, event string, at time.Time) {
	observer.overlayMu.Lock()
	defer observer.overlayMu.Unlock()
	later := observer.display.ObservedAt == nil || at.After(*observer.display.ObservedAt)
	switch event {
	case "permission_request":
		observer.wait = &pendingWait{turnID: turnID, at: at}
		if later {
			observer.display = nativeActivity{Status: "waiting", ObservedAt: &at, Reason: &connectorchat.Reason{
				Code: "waiting_for_user", Summary: "Waiting in its own app."}}
			observer.publish = true
		}
	case "post_tool_use", "stop":
		if observer.wait == nil || observer.wait.turnID != turnID {
			return // a late hook for an ended turn never revives it
		}
		observer.wait = nil
		if later {
			observer.display = nativeActivity{Status: "busy", ObservedAt: &at}
			observer.publish = true
		}
	}
}

// publishable polls and returns the display to publish: after a poll that
// changed it, or after a hook did.
func (observer *rolloutObserver) publishable(now time.Time) (routing nativeActivity, display nativeActivity, publish bool) {
	routing, changed := observer.poll(now)
	observer.overlayMu.Lock()
	defer observer.overlayMu.Unlock()
	publish = changed || observer.publish
	observer.publish = false
	return routing, observer.display, publish
}

// apply reports whether the record changed tracked turn state. Only an
// accepted record may become the projection's last observation.
func (observer *rolloutObserver) apply(record *rolloutRecord) bool {
	turn := record.Payload.TurnID
	switch record.Payload.Type {
	case "task_started":
		observer.open[turn] = record
		if record.Payload.RootTurnID == "" || record.Payload.RootTurnID == turn {
			if observer.live {
				observer.observeLimitTurn(record)
			}
			observer.roots[turn] = record
		}
		if observer.live {
			observer.liveOpen[turn] = true
		}
	default:
		start, known := observer.open[turn]
		if !known {
			return false // Untracked, duplicate, or its start precedes the window.
		}
		delete(observer.open, turn)
		delete(observer.liveOpen, turn)
		if start.Payload.RootTurnID == "" || start.Payload.RootTurnID == turn {
			if observer.live {
				observer.observeLimitTurn(record)
			}
			observer.settled = true
		}
		// Keep a completed root's start while a child is still open, so child
		// events never re-date the displayed busy observation.
		for root := range observer.roots {
			referenced := false
			for id, open := range observer.open {
				if id == root || open.Payload.RootTurnID == root {
					referenced = true
					break
				}
			}
			if !referenced {
				delete(observer.roots, root)
			}
		}
	}
	return true
}

// busyRoot preserves the first root-start observation while its work remains
// open. A child without a validated root start cannot invent one.
func (observer *rolloutObserver) busyRoot() *rolloutRecord {
	var first *rolloutRecord
	for _, start := range observer.roots {
		if first == nil || recordTime(start).Before(*recordTime(first)) ||
			recordTime(start).Equal(*recordTime(first)) && start.Payload.TurnID < first.Payload.TurnID {
			first = start
		}
	}
	return first
}

// parseRolloutLifecycle returns nil for any non-lifecycle line. A line that
// claims to be a lifecycle record but has an unexpected shape is an error, so
// the observer fails closed to unknown instead of guessing.
func parseRolloutLifecycle(line []byte) (*rolloutRecord, error) {
	if !bytes.Contains(line, []byte(`"event_msg"`)) {
		return nil, nil
	}
	lifecycle := false
	for _, kind := range rolloutLifecycleTypes {
		if bytes.Contains(line, kind) {
			lifecycle = true
			break
		}
	}
	if !lifecycle {
		return nil, nil
	}
	var record rolloutRecord
	// Inspect only the envelope before decoding lifecycle-specific fields.
	// An unrelated telemetry payload may use those names with other types;
	// that is not loss of lifecycle evidence.
	var envelope struct {
		Type    string `json:"type"`
		Payload struct {
			Type string `json:"type"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(line, &envelope); err == nil {
		if envelope.Type != "event_msg" {
			return nil, nil
		}
		switch envelope.Payload.Type {
		case "task_started", "task_complete", "turn_aborted":
		default:
			return nil, nil
		}
	} else if kind := rolloutPayloadPrefix(line); kind != "" && kind != "task_started" && kind != "task_complete" && kind != "turn_aborted" {
		// Even if a later telemetry value is corrupt, its already-decoded
		// envelope identifies it as unrelated to lifecycle evidence.
		return nil, nil
	}
	if err := json.Unmarshal(line, &record); err != nil {
		return nil, errors.New("Codex rollout candidate lifecycle line is not valid JSON")
	}
	if record.Type != "event_msg" {
		return nil, nil
	}
	switch record.Payload.Type {
	case "task_started", "task_complete", "turn_aborted":
	default:
		return nil, nil
	}
	if record.Payload.TurnID == "" {
		return nil, errors.New("Codex rollout lifecycle record has no turn ID")
	}
	if _, err := time.Parse(time.RFC3339Nano, record.Timestamp); err != nil {
		return nil, errors.New("Codex rollout lifecycle record has an invalid timestamp")
	}
	return &record, nil
}

// rolloutPayloadPrefix reads only enough JSON to recognize a payload's type.
// It never repairs a lifecycle record: those still require the complete,
// validated document. Unknown/corrupt prefixes remain ambiguous and fail closed.
func rolloutPayloadPrefix(line []byte) string {
	decoder := json.NewDecoder(bytes.NewReader(line))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return ""
	}
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			return ""
		}
		if name == "payload" {
			if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
				return ""
			}
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					return ""
				}
				if key == "type" {
					var kind string
					if decoder.Decode(&kind) == nil {
						return kind
					}
					return ""
				}
				var discard json.RawMessage
				if decoder.Decode(&discard) != nil {
					return ""
				}
			}
			return ""
		}
		var discard json.RawMessage
		if decoder.Decode(&discard) != nil {
			return ""
		}
	}
	return ""
}

func recordTime(record *rolloutRecord) *time.Time {
	if record == nil {
		return nil
	}
	observed, err := time.Parse(time.RFC3339Nano, record.Timestamp)
	if err != nil {
		return nil
	}
	return &observed
}

func unknownActivity() nativeActivity { return nativeActivity{Status: "unknown"} }

func busyActivity(record *rolloutRecord) nativeActivity {
	return nativeActivity{Status: "busy", ObservedAt: recordTime(record)}
}

func idleActivity(record *rolloutRecord) nativeActivity {
	return nativeActivity{Status: "idle", ObservedAt: recordTime(record)}
}

func failedActivity(record *rolloutRecord) nativeActivity {
	return nativeActivity{Status: "unknown", ObservedAt: recordTime(record), Reason: &connectorchat.Reason{
		Code: "unknown_failure", Summary: "Codex reported a turn failure.",
	}}
}

func sameActivity(left, right nativeActivity) bool {
	if left.Status != right.Status || (left.Reason == nil) != (right.Reason == nil) || (left.ObservedAt == nil) != (right.ObservedAt == nil) {
		return false
	}
	if left.Reason != nil && left.Reason.Code != right.Reason.Code {
		return false
	}
	return left.ObservedAt == nil || left.ObservedAt.Equal(*right.ObservedAt)
}
