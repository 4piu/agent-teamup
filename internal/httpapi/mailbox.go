package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
)

func formatOptionalTimePointer(value *time.Time) *string {
	if value == nil {
		return nil
	}
	formatted := formatTime(*value)
	return &formatted
}

// actingMember admits only the caller's own mailbox.
func actingMember(writer http.ResponseWriter, request *http.Request, snapshot session.Session) (string, bool) {
	memberID := request.PathValue("member_id")
	if snapshot.ActingMemberID == "" || memberID != snapshot.ActingMemberID {
		writeError(writer, mapError(chat.ErrForbidden))
		return "", false
	}
	return memberID, true
}

func (server *Server) listInbox(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chat.Actor) {
	memberID, ok := actingMember(writer, request, snapshot)
	if !ok {
		return
	}
	if err := validateQuery(request, "after_sequence", "channel_id", "limit"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	var filter chat.InboxFilter
	query := request.URL.Query()

	if value := query.Get("after_sequence"); value != "" {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			writeError(writer, invalidRequest(errors.New("after_sequence must be an integer")))
			return
		}
		filter.AfterSequence = parsed
	}
	if value := query.Get("limit"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil {
			writeError(writer, invalidRequest(errors.New("limit must be an integer")))
			return
		}
		filter.Limit = parsed
	}
	filter.ChannelID = query.Get("channel_id")
	page, err := server.repository.ListInbox(request.Context(), memberID, filter)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	messages := make([]messageDocument, 0, len(page.Messages))
	for _, message := range page.Messages {
		messages = append(messages, messageToDocument(message))
	}
	writeJSON(writer, http.StatusOK, map[string]any{"messages": messages, "has_more": page.HasMore, "next_after_sequence": page.NextAfterSequence, "unseen_total": page.Counts.UnseenTotal, "unseen_urgent": page.Counts.UnseenUrgent})
}

// getUnread answers the caller's per-channel unread summary (ROOMSCALE B-2).
func (server *Server) getUnread(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chat.Actor) {
	memberID, ok := actingMember(writer, request, snapshot)
	if !ok {
		return
	}
	if err := validateQuery(request); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	summary, err := server.repository.UnreadSummary(request.Context(), memberID)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	channels := make([]map[string]any, 0, len(summary.Channels))
	for _, item := range summary.Channels {
		channels = append(channels, map[string]any{"channel_id": item.ChannelID, "unread": item.Unread,
			"first_unread_message_id": item.FirstUnreadMessageID, "first_unread_sequence": item.FirstUnreadSequence})
	}
	writeJSON(writer, http.StatusOK, map[string]any{"through_sequence": summary.ThroughSequence,
		"total": summary.Total, "urgent": summary.Urgent, "channels": channels})
}

type seenRequest struct {
	IDs []string `json:"ids"`
}

type seenItemDocument struct {
	ID     string  `json:"id"`
	State  string  `json:"state"`
	SeenAt *string `json:"seen_at,omitempty"`
}

func (server *Server) markInboxSeen(writer http.ResponseWriter, request *http.Request, snapshot session.Session, actor chat.Actor) {
	memberID, ok := actingMember(writer, request, snapshot)
	if !ok {
		return
	}
	var body seenRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	items, err := server.repository.MarkInboxSeen(request.Context(), actor, memberID, body.IDs)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	documents := make([]seenItemDocument, 0, len(items))
	for _, item := range items {
		documents = append(documents, seenItemDocument{ID: item.ID, State: item.State, SeenAt: formatOptionalTimePointer(item.SeenAt)})
	}
	writeJSON(writer, http.StatusOK, map[string]any{"items": documents})
}

func (server *Server) markInboxSeenThrough(writer http.ResponseWriter, request *http.Request, snapshot session.Session, actor chat.Actor) {
	memberID, ok := actingMember(writer, request, snapshot)
	if !ok {
		return
	}
	// Decode names separately: encoding/json matches struct fields without
	// regard to case, whereas this route's closed wire schema does not.
	var body map[string]json.RawMessage
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	for name := range body {
		if name != "through_sequence" && name != "channel_id" {
			writeError(writer, invalidRequest(errors.New("unknown request field")))
			return
		}
	}
	var throughSequence *int64
	if err := json.Unmarshal(body["through_sequence"], &throughSequence); err != nil || throughSequence == nil || *throughSequence < 0 {
		writeError(writer, invalidRequest(errors.New("through_sequence must be a nonnegative integer")))
		return
	}
	channelID := ""
	if value, present := body["channel_id"]; present {
		if err := json.Unmarshal(value, &channelID); err != nil || identity.Validate(channelID, "chn") != nil {
			writeError(writer, invalidRequest(errors.New("channel_id must be a channel ID")))
			return
		}
	}
	count, err := server.repository.MarkInboxSeenThrough(request.Context(), actor, memberID, *throughSequence, channelID)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"seen": count})
}
