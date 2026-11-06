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

// turnRecord is the raw record and identity of the turn in progress. A turn is
// read from the app's result frames alone (AUTORESUME L-11): its frames are
// every frame after the previous result (or from the process start) up to and
// including its own, and its request is the landed prompt its result's
// user_message_uuid names. A result without one ends a turn the app started
// itself, which names no request. Landing only notes the prompt; nothing but
// a result ends or begins a turn, so no landing, start marker or ordering of
// them can change the record.
type turnRecord struct {
	trace         turnTrace
	pending       map[string]bool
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

func (t *turnRecord) end(resultFor messageIDField) endedTurn {
	request := ""
	if resultFor.present && resultFor.value != nil && t.pending[*resultFor.value] {
		request = *resultFor.value
		delete(t.pending, request)
	}
	turn := endedTurn{frames: t.trace.take(), request: request, since: t.since, streamLimited: t.streamLimited}
	t.since, t.streamLimited = time.Now(), false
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
