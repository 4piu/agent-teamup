package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

type roomActionSentDocument struct {
	MessageID        string  `json:"message_id"`
	ChannelID        string  `json:"channel_id"`
	AcceptedSequence int64   `json:"accepted_sequence"`
	CreatedAt        string  `json:"created_at"`
	SessionID        *string `json:"session_id"`
}

type roomActionAcknowledgedDocument struct {
	MessageID      string  `json:"message_id"`
	AcknowledgedAt string  `json:"acknowledged_at"`
	SessionID      *string `json:"session_id"`
}

// getRoomActions answers what a member sent and acknowledged within a time
// window, for an operator or an active coordinator.
func (server *Server) getRoomActions(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	if err := validateQuery(request, "from_us", "to_us", "limit", "cursor"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	values := request.URL.Query()
	query := chat.RoomActionsQuery{MemberID: request.PathValue("member_id"), Cursor: values.Get("cursor")}
	for _, field := range []struct {
		name   string
		target *int64
	}{{"from_us", &query.FromUS}, {"to_us", &query.ToUS}} {
		raw := values.Get(field.name)
		if raw == "" {
			writeError(writer, invalidRequest(errors.New("from_us and to_us are required")))
			return
		}
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			writeError(writer, invalidRequest(errors.New(field.name+" must be an integer")))
			return
		}
		*field.target = parsed
	}
	// Omitting limit or cursor uses the default; a present value must be one
	// OpenAPI allows (limit 1..100, a non-empty cursor).
	if values.Has("limit") {
		parsed, err := strconv.Atoi(values.Get("limit"))
		if err != nil || parsed < 1 {
			writeError(writer, invalidRequest(errors.New("limit must be an integer from 1")))
			return
		}
		query.Limit = parsed
	}
	if values.Has("cursor") && query.Cursor == "" {
		writeError(writer, invalidRequest(errors.New("cursor must not be empty")))
		return
	}
	page, err := server.repository.ListRoomActions(request.Context(), actor, query)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	sent := make([]roomActionSentDocument, 0, len(page.Sent))
	for _, item := range page.Sent {
		sent = append(sent, roomActionSentDocument{MessageID: item.MessageID, ChannelID: item.ChannelID,
			AcceptedSequence: item.AcceptedSequence, CreatedAt: formatTime(item.CreatedAt), SessionID: item.SessionID})
	}
	acknowledged := make([]roomActionAcknowledgedDocument, 0, len(page.Acknowledged))
	for _, item := range page.Acknowledged {
		acknowledged = append(acknowledged, roomActionAcknowledgedDocument{MessageID: item.MessageID,
			AcknowledgedAt: formatTime(item.AcknowledgedAt), SessionID: item.SessionID})
	}
	var next *string
	if page.NextCursor != "" {
		next = &page.NextCursor
	}
	writeJSON(writer, http.StatusOK, map[string]any{"sent": sent, "acknowledged": acknowledged, "has_more": page.HasMore, "next_cursor": next})
}
