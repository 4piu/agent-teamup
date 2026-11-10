package claude

import (
	"bytes"
	"encoding/json"
	"errors"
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
	// TraceNote is why the transcript couldn't be judged, if so (L-10).
	TraceNote string
}

// UsageWindow is one window of a rate_limit_event frame.
type UsageWindow struct {
	ObservedAt    time.Time
	Source        string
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
	trace   turnTrace
	pending map[string]bool
	// offset is the transcript's size when the previous turn ended (or when
	// the app first said init): this turn's records are the bytes after it.
	// It is a byte position, never a time, so records and turn boundaries in
	// one clock tick cannot be confused. offsetKnown is false until set.
	offset        int64
	offsetKnown   bool
	streamLimited bool
}

type endedTurn struct {
	frames        []json.RawMessage
	request       string
	offset        int64
	offsetKnown   bool
	streamLimited bool
}

func newTurnRecord() turnRecord {
	return turnRecord{pending: map[string]bool{}}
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
	turn := endedTurn{frames: t.trace.take(), request: request, offset: t.offset, offsetKnown: t.offsetKnown, streamLimited: t.streamLimited}
	t.streamLimited = false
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
			Utilization json.RawMessage `json:"utilization"`
			ResetsAt    json.RawMessage `json:"resetsAt"`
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
		var utilization float64
		if !ok || len(window.Utilization) == 0 || bytes.Equal(bytes.TrimSpace(window.Utilization), []byte("null")) || json.Unmarshal(window.Utilization, &utilization) != nil || math.IsNaN(utilization) {
			continue
		}
		w := UsageWindow{Slot: slot.name, WindowMinutes: slot.minutes, UsedPercent: math.Max(0, math.Min(100, utilization*100))}
		var seconds int64
		if json.Unmarshal(window.ResetsAt, &seconds) == nil && seconds > 0 {
			w.ResetsAt = time.Unix(seconds, 0).UTC()
		}
		out = append(out, w)
	}
	return out
}

// transcriptScan is what one look at the transcript found.
type transcriptScan struct {
	found    bool
	reset    time.Time
	boundary int64 // the size observed: the next turn's records start here
	ok       bool  // false when the end of the file could not be observed
	// err is why the file could not be judged: unreadable, or shorter than
	// from. The turn then has the stream signal alone (L-10); boundary is
	// still the file's end when ok.
	err error
}

// errTranscriptShrank is the read of a transcript shorter than where the
// last read ended.
var errTranscriptShrank = errors.New("the conversation file is shorter than where it was last read")

// transcriptEnd is the size of the transcript before the app starts; a
// missing file is empty (L-10).
func transcriptEnd(path string) (int64, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// scanTranscript looks, in the bytes of the conversation transcript after
// from, for the app's synthetic usage-limit record (L-10). The reset is the
// newest such record's rate_limit_info.resetsAt, else its quotaLimits
// resetsAt, else zero. The file is observed once: its size at that moment
// bounds the read and is returned as the boundary, so a record appended
// between this read and the next can't fall between them. A missing file is
// empty. At most maximumTranscriptTail bytes are read, the newest. A file
// that can't be read, or is smaller than from, is never guessed at: err is
// set and the turn is judged by the stream alone.
func scanTranscript(path string, from int64) transcriptScan {
	if path == "" {
		return transcriptScan{}
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		scan := transcriptScan{boundary: 0, ok: true}
		if from > 0 {
			// Gone since it was last read: shorter than the last end.
			scan.err = errTranscriptShrank
		}
		return scan
	}
	if err != nil {
		// Unreadable; its end may still be seen.
		if info, serr := os.Stat(path); serr == nil {
			return transcriptScan{boundary: info.Size(), ok: true, err: err}
		}
		return transcriptScan{err: err}
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return transcriptScan{err: err}
	}
	size := info.Size()
	scan := transcriptScan{boundary: size, ok: true}
	if size < from {
		scan.err = errTranscriptShrank
		return scan
	}
	if size == from {
		return scan
	}
	start := from
	if size-start > maximumTranscriptTail {
		start = size - maximumTranscriptTail
	}
	data, err := io.ReadAll(io.NewSectionReader(file, start, size-start))
	if err != nil {
		scan.err = err
		return scan
	}
	if start > from {
		// The tail cut the first line.
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[i+1:]
		} else {
			return scan
		}
	}
	lines := bytes.Split(data, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		var record struct {
			Type   string `json:"type"`
			Error  string `json:"error"`
			Params struct {
				Info struct {
					ResetsAt int64 `json:"resetsAt"`
				} `json:"rate_limit_info"`
			} `json:"apiErrorParams"`
			Quota struct {
				ResetsAt int64 `json:"resetsAt"`
			} `json:"quotaLimits"`
		}
		if json.Unmarshal(lines[i], &record) != nil || record.Type != "assistant" || record.Error != "rate_limit" {
			continue
		}
		epoch := record.Params.Info.ResetsAt
		if epoch <= 0 {
			epoch = record.Quota.ResetsAt
		}
		scan.found = true
		if epoch > 0 {
			scan.reset = time.Unix(epoch, 0).UTC()
		}
		return scan
	}
	return scan
}
