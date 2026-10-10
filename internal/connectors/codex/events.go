package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// A live.snapshot is encoded on one SSE data line and the public server permits
// up to 24 MiB for that initial snapshot.
const maximumSSELineBytes = 24<<20 + 1024

type serverEvent struct {
	id, kind, data string
}

func (room *localRoom) events(ctx context.Context) {
	ctx = connectorchat.Passive(ctx)
	for ctx.Err() == nil {
		session := room.currentSession()
		err := room.watchEvents(ctx, session)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			room.setConnected(false)
			probeCtx, cancel := context.WithTimeout(ctx, localRequestTimeout)
			_ = room.ensureConnected(probeCtx)
			cancel()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (room *localRoom) watchEvents(ctx context.Context, session roomSession) error {
	room.mu.RLock()
	cursor := room.eventCursor
	room.mu.RUnlock()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"http://teamup.local/v1/events?after_sequence="+strconv.FormatInt(cursor, 10), nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "TeamupSession "+session.handle)
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set(connectorchat.IntentHeader, connectorchat.IntentPassive)
	response, err := session.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		var envelope struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &envelope)
		return &localAPIError{status: response.StatusCode, code: envelope.Error.Code}
	}
	if mediaType := strings.SplitN(response.Header.Get("Content-Type"), ";", 2)[0]; mediaType != "text/event-stream" {
		return errors.New("Teamup event stream returned an unexpected content type")
	}
	room.setConnected(true)
	return readServerEvents(response.Body, func(event serverEvent) error {
		return room.observeEvent(ctx, event)
	})
}

func readServerEvents(reader io.Reader, observe func(serverEvent) error) error {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), maximumSSELineBytes)
	var event serverEvent
	dispatch := func() error {
		if event.kind == "" && event.data == "" && event.id == "" {
			return nil
		}
		value := event
		event = serverEvent{}
		return observe(value)
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if err := dispatch(); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		name, value, found := strings.Cut(line, ":")
		if found && strings.HasPrefix(value, " ") {
			value = value[1:]
		}
		switch name {
		case "id":
			event.id = value
		case "event":
			event.kind = value
		case "data":
			if event.data != "" {
				event.data += "\n"
			}
			event.data += value
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if err := dispatch(); err != nil {
		return err
	}
	return io.EOF
}

func (room *localRoom) observeEvent(ctx context.Context, event serverEvent) error {
	var cursor int64
	if event.id != "" && (event.kind == "durable.event" || event.kind == "durable.cursor") {
		parsed, err := strconv.ParseInt(event.id, 10, 64)
		if err != nil || parsed < 0 || strconv.FormatInt(parsed, 10) != event.id {
			return errors.New("Teamup event stream returned an invalid durable cursor")
		}
		cursor = parsed
	}
	if event.kind == "durable.event" {
		var durable struct {
			EventType string `json:"event_type"`
		}
		if err := json.Unmarshal([]byte(event.data), &durable); err != nil {
			return fmt.Errorf("decode Teamup durable event: %w", err)
		}
		if durable.EventType == "" {
			return errors.New("Teamup durable event omitted its event type")
		}
		if strings.HasPrefix(durable.EventType, "channel.") {
			if err := room.refreshContext(ctx); err != nil {
				return err
			}
		}
	}
	if cursor > 0 {
		room.mu.Lock()
		if cursor > room.eventCursor {
			room.eventCursor = cursor
		}
		room.mu.Unlock()
	}
	return nil
}

func (room *localRoom) refreshContext(ctx context.Context) error {
	var snapshot contextSnapshot
	if err := room.request(ctx, http.MethodGet, "/v1/snapshot", nil, nil, &snapshot); err != nil {
		return err
	}
	attachment := room.Attachment()
	channels, instructions := connectorchat.AssignedContext(snapshot, attachment.MemberID)
	room.mu.Lock()
	room.recordInstructionChangesLocked(instructions)
	room.attachment.ChannelIDs = channels
	room.attachment.Instructions = instructions
	room.mu.Unlock()
	return nil
}
