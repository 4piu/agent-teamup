package copilotadapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

// logSettle is the wait between a prompt's result and the read of the
// session's event log : Copilot appends the turn's
// session.error a few milliseconds around the result. A variable only so a
// stress test of the landing cycle needn't spend it on every cycle.
var logSettle = 200 * time.Millisecond

// A local reply needs to reach the host before its request expires. Leave
// time to publish the adapter's end event and relay the reply.
const directTurnLogBudget = time.Second

// judgeDirectTurn keeps the normal log classification when it is available.
// A stalled file read never holds the conversation open. Only one such read
// may be outstanding on the adapter, and it cannot publish a late turn event.
func (a *Adapter) judgeDirectTurn(request context.Context, id string, judge func() adapter.Event) adapter.Event {
	fallback := adapter.Event{Kind: adapter.Idle, RequestID: id, TraceNote: unreadableLogNote}
	now := time.Now()
	deadline := now.Add(directTurnLogBudget)
	if hostDeadline, ok := request.Deadline(); ok && hostDeadline.After(now) {
		if reserve := hostDeadline.Add(-directTurnLogBudget); reserve.Before(deadline) {
			deadline = reserve
		}
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	settled := time.NewTimer(logSettle)
	defer settled.Stop()
	select {
	case <-ctx.Done():
		return fallback
	case <-settled.C:
	}
	if ctx.Err() != nil || !a.readingLog.CompareAndSwap(false, true) {
		return fallback
	}
	ended := make(chan adapter.Event, 1)
	go func() {
		event := judge()
		a.readingLog.Store(false)
		ended <- event
	}()
	select {
	case event := <-ended:
		return event
	case <-ctx.Done():
		return fallback
	}
}

// maximumTurnTrace bounds the lines kept for one refused turn:
// the oldest are dropped first.
const maximumTurnTrace = 256 << 10

const unreadableLogNote = "Copilot's session log couldn't be read; the turn's end was judged from its answer alone."

// sessionLog is the starting point of one turn in Copilot's event log.
type sessionLog struct {
	path  string
	start int64
	ok    bool
}

// logPathFor is <copilot home>/session-state/<session>/events.jsonl, with the
// home Copilot itself uses: $COPILOT_HOME, else ~/.copilot.
func logPathFor(session string) (string, error) {
	home := os.Getenv("COPILOT_HOME")
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(h, ".copilot")
	}
	return filepath.Join(home, "session-state", session, "events.jsonl"), nil
}

// markLog notes the size of the session's log before the prompt is sent.
func markLog(session string) sessionLog {
	path, err := logPathFor(session)
	if err != nil {
		return sessionLog{}
	}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return sessionLog{path: path, ok: true}
	case err != nil || !info.Mode().IsRegular():
		return sessionLog{}
	}
	f, err := os.Open(path)
	if err != nil {
		return sessionLog{}
	}
	f.Close()
	return sessionLog{path: path, start: info.Size(), ok: true}
}

// judge reports how the turn that just ended, with the given request, is
// judged from the lines the log gained since the mark.
func (l sessionLog) judge(requestID string) adapter.Event {
	idle := adapter.Event{Kind: adapter.Idle, RequestID: requestID}
	if !l.ok {
		idle.TraceNote = unreadableLogNote
		return idle
	}
	lines, err := l.read()
	if err != nil {
		idle.TraceNote = unreadableLogNote
		return idle
	}
	type record struct {
		Type string `json:"type"`
		Data struct {
			MessageID          string          `json:"messageId"`
			OriginatingMessage string          `json:"originatingMessageId"`
			ErrorType          string          `json:"errorType"`
			ErrorCode          string          `json:"errorCode"`
			StatusCode         json.RawMessage `json:"statusCode"`
		} `json:"data"`
	}
	var message string
	var found bool
	var errs []record
	for _, line := range lines {
		var r record
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		switch r.Type {
		case "user.message":
			if !found {
				message, found = r.Data.MessageID, true
			}
		case "session.error":
			errs = append(errs, r)
		}
	}
	if !found || message == "" {
		return idle
	}
	// Every error tied to the turn is checked for a limit before any other
	// error is put on record; the first other error gives the note.
	var other *record
	for i, r := range errs {
		if r.Data.OriginatingMessage != message {
			continue
		}
		switch r.Data.ErrorType {
		case "rate_limit", "quota":
			return adapter.Event{Kind: adapter.Limited, RequestID: requestID, RawFrames: capTrace(lines)}
		}
		if other == nil {
			other = &errs[i]
		}
	}
	if other != nil {
		r := *other
		note := "Copilot reported an error: " + r.Data.ErrorType
		if r.Data.ErrorCode != "" {
			note += " · " + r.Data.ErrorCode
		}
		var status int
		if json.Unmarshal(r.Data.StatusCode, &status) == nil && status != 0 {
			note += " · HTTP " + strconv.Itoa(status)
		}
		idle.TraceNote = note
		idle.Failed = true
	}
	return idle
}

// read returns the complete lines after the starting point; a last line
// without its newline isn't read.
func (l sessionLog) read() ([][]byte, error) {
	f, err := os.Open(l.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() < l.start {
		return nil, fmt.Errorf("the log is shorter than before the turn")
	}
	if _, err = f.Seek(l.start, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
		data = data[:i+1]
	} else {
		return nil, nil
	}
	var lines [][]byte
	for _, line := range bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n")) {
		if len(line) > 0 {
			lines = append(lines, line)
		}
	}
	return lines, nil
}

func capTrace(lines [][]byte) []json.RawMessage {
	size := 0
	for _, line := range lines {
		size += len(line)
	}
	for size > maximumTurnTrace && len(lines) > 0 {
		size -= len(lines[0])
		lines = lines[1:]
	}
	out := make([]json.RawMessage, len(lines))
	for i, line := range lines {
		out[i] = json.RawMessage(append([]byte(nil), line...))
	}
	return out
}
