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

	"github.com/4piu/agent-teamup/internal/connectorprotocol"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

const maximumSSELineBytes = 24<<20 + 1024

type serverEvent struct {
	id, kind, data string
}

// openEvents is called only by the connection actor. A failed opening keeps
// the issued handle unless attachment failure precedence requires a fresh attempt.
func (room *Room) openEvents(ctx context.Context, current session) (io.ReadCloser, func(), error) {
	watchCtx, finish, valid := room.beginEventWatch(ctx, current.generation)
	if !valid {
		return nil, nil, errSessionRetired
	}
	room.mu.RLock()
	cursor := room.eventCursor
	room.mu.RUnlock()
	req, err := http.NewRequestWithContext(watchCtx, http.MethodGet,
		"http://teamup.local/v1/events?after_sequence="+strconv.FormatInt(cursor, 10), nil)
	if err != nil {
		finish()
		return nil, nil, err
	}
	req.Header.Set("Authorization", "TeamupSession "+current.handle)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set(connectorchat.IntentHeader, connectorchat.IntentPassive)
	response, err := current.client.Do(req)
	if err != nil {
		finish()
		return nil, nil, &transportError{cause: err}
	}
	if response.StatusCode != http.StatusOK {
		defer response.Body.Close()
		defer finish()
		data, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		var envelope struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &envelope)
		return nil, nil, &apiError{status: response.StatusCode, code: envelope.Error.Code, message: envelope.Error.Message}
	}
	if mediaType := strings.SplitN(response.Header.Get("Content-Type"), ";", 2)[0]; mediaType != "text/event-stream" {
		response.Body.Close()
		finish()
		return nil, nil, fmt.Errorf("%w: Teamup event stream returned an unexpected content type", errResponseInvalid)
	}
	return response.Body, finish, nil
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
	if room.isClosed() || room.currentSession().generation != source.generation {
		return nil
	}
	if event.kind == "live.snapshot" {
		return room.observeLiveSnapshot(source, event)
	}
	if event.kind == connectorprotocol.MemberLimitRetry {
		var retry connectorprotocol.LimitRetryEvent
		if err := json.Unmarshal([]byte(event.data), &retry); err != nil {
			return err
		}
		return room.observeLimitRetry(ctx, source.generation, retry)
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
		if !room.Connected() {
			return nil
		}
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

func (room *Room) observeLiveSnapshot(source session, event serverEvent) error {
	changed := false
	reset := false
	defer func() {
		if changed {
			if reset {
				room.notifyDelivery("reset")
			} else {
				room.notifyDelivery("state")
			}
		}
	}()
	var snapshot struct {
		Members     []connectorchat.Member `json:"members"`
		CursorReset *bool                  `json:"cursor_reset"`
		Cursor      json.RawMessage        `json:"cursor"`
	}
	if err := json.Unmarshal([]byte(event.data), &snapshot); err != nil {
		return fmt.Errorf("decode Teamup live snapshot: %w", err)
	}
	parsed, err := strconv.ParseInt(event.id, 10, 64)
	if err != nil || parsed < 0 || strconv.FormatInt(parsed, 10) != event.id {
		return errors.New("Teamup live snapshot has an invalid cursor")
	}
	if snapshot.CursorReset == nil {
		return errors.New("Teamup live snapshot has no reset flag")
	}
	if *snapshot.CursorReset {
		var cursor int64
		if err := json.Unmarshal(snapshot.Cursor, &cursor); err != nil || cursor != parsed || string(snapshot.Cursor) == "null" {
			return errors.New("Teamup live snapshot has an invalid reset cursor")
		}
	} else if snapshot.Cursor != nil {
		return errors.New("Teamup live snapshot has an invalid reset cursor")
	}
	reset = *snapshot.CursorReset
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.session.generation != source.generation {
		return nil
	}
	room.contextSnapshot.Members = append([]connectorchat.Member(nil), snapshot.Members...)
	if reset {
		room.eventCursor = parsed
		room.cursorSet = true
	}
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
