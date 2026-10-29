package localroom

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

const maximumSSELineBytes = 24<<20 + 1024

type serverEvent struct {
	id, kind, data string
}

func (room *Room) events(ctx context.Context) {
	ctx = connectorchat.Passive(ctx)
	for ctx.Err() == nil {
		current := room.currentSession()
		err := room.watchEvents(ctx, current)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			room.setEventsConnected(current.generation, false)
			if errors.Is(err, ErrReplaced) || errors.Is(err, ErrTeamupUpdated) || errors.Is(err, ErrRoomNeedsUpdate) || errors.Is(err, errClosed) {
				_ = room.finishFence()
				return
			}
			// ctx is passive: a failed probe hands the room to the dormant
			// loop rather than reattaching here.
			probeCtx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
			_ = room.EnsureConnected(probeCtx)
			cancel()
		}
		delay := room.noteEventReconnectFailure()
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (room *Room) watchEvents(ctx context.Context, current session) error {
	watchCtx, finish, currentGeneration := room.beginEventWatch(ctx, current.generation)
	if !currentGeneration {
		return errors.New("Teamup event stream belongs to a replaced session")
	}
	defer finish()
	room.mu.RLock()
	cursor := room.eventCursor
	room.mu.RUnlock()
	request, err := http.NewRequestWithContext(watchCtx, http.MethodGet,
		"http://teamup.local/v1/events?after_sequence="+strconv.FormatInt(cursor, 10), nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "TeamupSession "+current.handle)
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set(connectorchat.IntentHeader, connectorchat.IntentPassive)
	response, err := current.client.Do(request)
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
		return &apiError{status: response.StatusCode, code: envelope.Error.Code}
	}
	if mediaType := strings.SplitN(response.Header.Get("Content-Type"), ";", 2)[0]; mediaType != "text/event-stream" {
		return errors.New("Teamup event stream returned an unexpected content type")
	}
	room.setConnected(true)
	room.setEventsConnected(current.generation, true)
	return readServerEvents(response.Body, func(event serverEvent) error {
		return room.observeEvent(ctx, current, event)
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

func (room *Room) observeEvent(ctx context.Context, source session, event serverEvent) error {
	if room.currentSession().generation != source.generation {
		return nil
	}
	if event.kind == "mailbox.wake" {
		return room.observeMailboxWake(source, event.data)
	}
	if event.kind == "live.snapshot" {
		return room.observeResetSnapshot(source, event)
	}
	if event.kind == "live.member" {
		var member connectorchat.Member
		if err := json.Unmarshal([]byte(event.data), &member); err != nil {
			return fmt.Errorf("decode Teamup live member: %w", err)
		}
		room.mu.Lock()
		if room.session.generation != source.generation {
			room.mu.Unlock()
			return nil
		}
		found := false
		for i := range room.contextSnapshot.Members {
			if room.contextSnapshot.Members[i].ID == member.ID {
				room.contextSnapshot.Members[i] = member
				found = true
				break
			}
		}
		if !found {
			room.contextSnapshot.Members = append(room.contextSnapshot.Members, member)
		}
		own := member.ID == room.attachment.MemberID
		room.mu.Unlock()
		if own {
			room.notifyDelivery("state")
		}
		return nil
	}
	if event.kind == "connection.closed" {
		var closed struct {
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal([]byte(event.data), &closed); err != nil {
			return fmt.Errorf("decode Teamup connection close: %w", err)
		}
		if closed.Reason != "replaced" {
			return errors.New("Teamup connection closed for an unsupported reason")
		}
		room.markFenced(ErrReplaced)
		fmt.Fprintln(os.Stderr, ErrReplaced.Error())
		return ErrReplaced
	}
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
			EventType    string `json:"event_type"`
			ResourceType string `json:"resource_type"`
			Addressed    *bool  `json:"addressed"`
		}
		if err := json.Unmarshal([]byte(event.data), &durable); err != nil {
			return fmt.Errorf("decode Teamup durable event: %w", err)
		}
		if durable.EventType == "" {
			return errors.New("Teamup durable event omitted its event type")
		}
		if durable.ResourceType == "message" {
			if durable.Addressed == nil {
				room.noteDeliverySchemaViolation("Teamup stream schema violation: message event omitted addressed.")
			} else if durable.EventType == "message.accepted" && *durable.Addressed {
				room.notifyDelivery("hint")
			}
		}
		if strings.HasPrefix(durable.EventType, "channel.") || durable.EventType == "room.instructions.updated" || durable.EventType == "config.changed" {
			if err := room.refreshContext(connectorchat.Passive(ctx), source); err != nil {
				return err
			}
		}
	}
	if cursor > 0 {
		room.mu.Lock()
		if room.session.generation == source.generation && cursor > room.eventCursor {
			room.eventCursor = cursor
		}
		room.mu.Unlock()
	}
	return nil
}

func (room *Room) observeResetSnapshot(source session, event serverEvent) error {
	changed := false
	defer func() {
		if changed {
			room.notifyDelivery("reset")
		}
	}()
	var snapshot struct {
		Members     []connectorchat.Member `json:"members"`
		CursorReset bool                   `json:"cursor_reset"`
		Cursor      int64                  `json:"cursor"`
	}
	if err := json.Unmarshal([]byte(event.data), &snapshot); err != nil {
		return fmt.Errorf("decode Teamup live snapshot: %w", err)
	}
	parsed, err := strconv.ParseInt(event.id, 10, 64)
	if err != nil || parsed < 0 || strconv.FormatInt(parsed, 10) != event.id || !snapshot.CursorReset || snapshot.Cursor != parsed {
		return errors.New("Teamup live snapshot has an invalid reset cursor")
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.session.generation != source.generation {
		return nil
	}
	room.contextSnapshot.Members = append([]connectorchat.Member(nil), snapshot.Members...)
	room.eventCursor = snapshot.Cursor
	room.cursorSet = true
	changed = true
	return nil
}

func (room *Room) refreshContext(ctx context.Context, source session) error {
	ctx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
	defer cancel()
	var snapshot connectorchat.ContextSnapshot
	if err := request(ctx, source.client, http.MethodGet, "/v1/snapshot", nil, source.handle, nil, &snapshot); err != nil {
		return err
	}
	return room.applyContext(snapshot, source.generation)
}

// RefreshContext rereads this member's channels and instructions with the
// caller's intent: a use may reattach, passive work never does. Changes are
// recorded exactly as an event-driven refresh records them.
func (room *Room) RefreshContext(ctx context.Context) error {
	var snapshot connectorchat.ContextSnapshot
	generation, err := room.doOnSession(ctx, http.MethodGet, "/v1/snapshot", nil, nil, &snapshot)
	if err != nil {
		return err
	}
	return room.applyContext(snapshot, generation)
}

// applyContext records a snapshot read on session generation, unless the room
// has since closed or moved to another session.
func (room *Room) applyContext(snapshot connectorchat.ContextSnapshot, generation uint64) error {
	changed := false
	defer func() {
		if changed {
			room.notifyDelivery("state")
		}
	}()
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.closed || room.session.generation != generation {
		return nil
	}
	if snapshot.Settings != nil {
		if err := snapshot.Settings.Validate(); err != nil {
			return fmt.Errorf("Teamup sent settings this connector can't use: %w", err)
		}
	}
	if err := room.recordRoomInstructionsLocked(snapshot.RoomInstructions); err != nil {
		return err
	}
	if snapshot.Settings != nil {
		room.session.settings = *snapshot.Settings
	}
	channels, instructions := connectorchat.AssignedContext(snapshot, room.attachment.MemberID)
	room.recordInstructionChangesLocked(instructions)
	room.attachment.ChannelIDs = channels
	room.attachment.Instructions = instructions
	room.contextSnapshot = snapshot
	changed = true
	return nil
}
