package teamup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/4piu/agent-teamup/localapi"
)

// maximumEventLineBytes bounds one stream line. The room's live snapshot is
// the largest thing it writes and is bounded by the room's own snapshot limit.
const maximumEventLineBytes = 8 << 20

// ErrStreamEnded is returned when the room closed the event stream cleanly.
var ErrStreamEnded = errors.New("the room closed the event stream")

// StreamOpenedEvent is the EventType WatchEvents passes to handle, once per
// stream, when the room's opening snapshot frame arrives. Anything admitted
// before that frame is in a read made after it; anything later is an event.
const StreamOpenedEvent = "stream.opened"

// Event is the part of a durable room event the manager reads.
type Event struct {
	Sequence        int64  `json:"sequence"`
	EventType       string `json:"event_type"`
	TargetServiceID string `json:"target_service_id"`
}

// WatchEvents streams the room's durable events after the cursor, calling
// handle for each in order, and progress with every cursor position the room
// reports, events or not. It returns the last cursor it saw and why the
// stream stopped: ErrStreamEnded for a clean close, otherwise the failure. A
// caller reconnects from the returned cursor, so no event is skipped.
func (client *Client) WatchEvents(ctx context.Context, after int64, handle func(Event), progress func(cursor int64)) (int64, error) {
	if client == nil || client.http == nil {
		return after, errors.New("Teamup client is not initialized")
	}
	request, err := localapi.NewRequest(ctx, client.document.SessionHandle, http.MethodGet,
		"/v1/events?after_sequence="+strconv.FormatInt(after, 10), nil,
		map[string]string{intentHeader: intentPassive, "Accept": "text/event-stream"})
	if err != nil {
		return after, err
	}
	reply, err := client.http.Do(request)
	if err != nil {
		return after, err
	}
	defer reply.Body.Close()
	if reply.StatusCode != http.StatusOK {
		failure := &ResponseError{Status: reply.StatusCode}
		data, _ := io.ReadAll(io.LimitReader(reply.Body, maximumResponseBytes))
		var envelope struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		if json.Unmarshal(data, &envelope) == nil {
			failure.Code, failure.Message = envelope.Error.Code, envelope.Error.Message
		}
		return after, failure
	}
	cursor := after
	scanner := bufio.NewScanner(reply.Body)
	scanner.Buffer(make([]byte, 0, 64<<10), maximumEventLineBytes)
	var id, kind string
	opened := false
	var data bytes.Buffer
	dispatch := func() error {
		defer func() { id, kind = "", ""; data.Reset() }()
		if kind == "live.snapshot" {
			if !opened {
				opened = true
				handle(Event{EventType: StreamOpenedEvent})
			}
			return nil
		}
		if kind != "durable.event" && kind != "durable.cursor" {
			return nil
		}
		if kind == "durable.event" {
			var event Event
			if err := json.Unmarshal(data.Bytes(), &event); err != nil {
				return fmt.Errorf("decode room event: %w", err)
			}
			handle(event)
		}
		if position, err := strconv.ParseInt(id, 10, 64); err == nil && position > cursor {
			cursor = position
			progress(cursor)
		}
		return nil
	}
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			if err := dispatch(); err != nil {
				return cursor, err
			}
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "id: "):
			id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			kind = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(line, "data: "))
		}
	}
	if err := scanner.Err(); err != nil {
		return cursor, err
	}
	if err := ctx.Err(); err != nil {
		return cursor, err
	}
	return cursor, ErrStreamEnded
}
