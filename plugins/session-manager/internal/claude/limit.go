package claude

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"os"
	"time"
)

const (
	// maximumTurnTrace bounds the raw frames kept for one turn (AUTORESUME
	// L-11): the oldest are dropped first.
	maximumTurnTrace = 256 << 10
	// maximumTranscriptTail bounds how much of the end of the transcript is
	// read at a turn's end to find the usage-limit record (L-10).
	maximumTranscriptTail = 256 << 10
)

// LimitedTurn describes a turn that ended because the account is at its usage
// limit. ResetAt is zero when the app did not say. Frames are the turn's raw
// stream frames in order.
type LimitedTurn struct {
	// RequestID is the landed prompt that opened the turn; empty for a turn
	// Claude started itself.
	RequestID string
	ResetAt   time.Time
	Frames    []json.RawMessage
}

// UsageWindow is one window of a rate_limit_event frame.
type UsageWindow struct {
	Slot          string
	WindowMinutes int
	UsedPercent   float64
	ResetsAt      time.Time
}

// turnRecord is the identity and raw record of the turn in progress. A turn is
// read from the app's own markers, never from the order of Teamup's landings
// (AUTORESUME L-11): it begins at the app's command_lifecycle started for a
// landed prompt and ends at the result. It is one small state machine:
//
//	land(X)    Teamup wrote prompt X. X waits in pending, with no turn: a
//	           prompt in the app's queue has none. Nothing else changes.
//	start(X)   the app took a prompt into a turn. If no turn is running, one
//	           begins here with a fresh record (the started frame is its first
//	           frame): its request is X when X is pending, none when the app
//	           started it itself. While a turn runs, a start is a queued
//	           prompt joining it and changes nothing.
//	add(frame) a stream frame belongs to the turn in progress.
//	end(r)     the result: the turn's record is handed out and the next turn
//	           starts empty; pending prompts stay pending. The turn names the
//	           prompt its result's user_message_uuid carries; a result with
//	           none ends a turn the app started itself, which names no request.
//
// A landing therefore never touches a turn's identity, frames or limit flag.
type turnRecord struct {
	trace         turnTrace
	pending       map[string]bool
	started       bool
	request       string
	since         time.Time
	streamLimited bool
}

type endedTurn struct {
	frames        []json.RawMessage
	request       string
	since         time.Time
	streamLimited bool
}

func newTurnRecord() turnRecord {
	return turnRecord{pending: map[string]bool{}, since: time.Now()}
}

func (t *turnRecord) add(frame []byte, rateLimited bool) {
	t.trace.add(frame)
	if rateLimited {
		t.streamLimited = true
	}
}

func (t *turnRecord) land(id string) {
	if t.pending == nil {
		t.pending = map[string]bool{}
	}
	t.pending[id] = true
}

// unland undoes land for a prompt whose write failed.
func (t *turnRecord) unland(id string) { delete(t.pending, id) }

// start follows add of the started frame itself.
func (t *turnRecord) start(id string) {
	pending := t.pending[id]
	delete(t.pending, id)
	if t.started {
		return
	}
	t.started = true
	t.trace.keepLast()
	t.since, t.streamLimited, t.request = time.Now(), false, ""
	if pending {
		t.request = id
	}
}

func (t *turnRecord) end(resultFor messageIDField) endedTurn {
	request := ""
	if resultFor.present && resultFor.value != nil {
		if id := *resultFor.value; id == t.request || t.pending[id] {
			request = id
			delete(t.pending, id)
		}
	}
	turn := endedTurn{frames: t.trace.take(), request: request, since: t.since, streamLimited: t.streamLimited}
	t.started, t.request, t.since, t.streamLimited = false, "", time.Now(), false
	return turn
}

// turnTrace keeps the stream frames of the turn in progress.
type turnTrace struct {
	frames [][]byte
	size   int
}

func (t *turnTrace) add(frame []byte) {
	t.frames = append(t.frames, bytes.Clone(frame))
	t.size += len(frame)
	for t.size > maximumTurnTrace && len(t.frames) > 0 {
		t.size -= len(t.frames[0])
		t.frames = t.frames[1:]
	}
}

// keepLast drops every frame but the newest.
func (t *turnTrace) keepLast() {
	if len(t.frames) > 1 {
		t.frames = t.frames[len(t.frames)-1:]
		t.size = len(t.frames[0])
	}
}

func (t *turnTrace) take() []json.RawMessage {
	out := make([]json.RawMessage, len(t.frames))
	for i, frame := range t.frames {
		out[i] = frame
	}
	t.frames, t.size = nil, 0
	return out
}

// usageWindows reads the windows of a rate_limit_event's rate_limit_info.
func usageWindows(raw json.RawMessage) []UsageWindow {
	var info struct {
		Windows map[string]struct {
			Utilization *float64 `json:"utilization"`
			ResetsAt    *int64   `json:"resetsAt"`
		} `json:"unifiedWindows"`
	}
	if json.Unmarshal(raw, &info) != nil {
		return []UsageWindow{}
	}
	out := []UsageWindow{}
	for _, slot := range []struct {
		name    string
		minutes int
	}{{"five_hour", 300}, {"seven_day", 10080}} {
		window, ok := info.Windows[slot.name]
		if !ok || window.Utilization == nil || *window.Utilization < 0 || math.IsNaN(*window.Utilization) {
			continue
		}
		w := UsageWindow{Slot: slot.name, WindowMinutes: slot.minutes, UsedPercent: *window.Utilization * 100}
		if window.ResetsAt != nil && *window.ResetsAt > 0 {
			w.ResetsAt = time.Unix(*window.ResetsAt, 0).UTC()
		}
		out = append(out, w)
	}
	return out
}

// transcriptLimit looks in the end of the conversation transcript for the
// app's synthetic usage-limit record written since the turn began (L-10). The
// reset is the record's rate_limit_info.resetsAt, else its quotaLimits
// resetsAt, else zero.
func transcriptLimit(path string, since time.Time) (found bool, reset time.Time) {
	if path == "" {
		return false, time.Time{}
	}
	file, err := os.Open(path)
	if err != nil {
		return false, time.Time{}
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return false, time.Time{}
	}
	offset := max(0, info.Size()-maximumTranscriptTail)
	data, err := io.ReadAll(io.NewSectionReader(file, offset, info.Size()-offset))
	if err != nil {
		return false, time.Time{}
	}
	if offset > 0 {
		// The first line may be partial.
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[i+1:]
		} else {
			return false, time.Time{}
		}
	}
	lines := bytes.Split(data, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		var record struct {
			Type      string    `json:"type"`
			Error     string    `json:"error"`
			Timestamp time.Time `json:"timestamp"`
			Params    struct {
				Info struct {
					ResetsAt int64 `json:"resetsAt"`
				} `json:"rate_limit_info"`
			} `json:"apiErrorParams"`
			Quota struct {
				ResetsAt int64 `json:"resetsAt"`
			} `json:"quotaLimits"`
		}
		if json.Unmarshal(lines[i], &record) != nil {
			continue
		}
		// Record timestamps have millisecond precision.
		if !record.Timestamp.IsZero() && record.Timestamp.Before(since.Truncate(time.Millisecond)) {
			return false, time.Time{}
		}
		if record.Type != "assistant" || record.Error != "rate_limit" {
			continue
		}
		epoch := record.Params.Info.ResetsAt
		if epoch <= 0 {
			epoch = record.Quota.ResetsAt
		}
		if epoch > 0 {
			reset = time.Unix(epoch, 0).UTC()
		}
		return true, reset
	}
	return false, time.Time{}
}
