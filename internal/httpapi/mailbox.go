package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/session"
)

func formatOptionalTimePointer(value *time.Time) *string {
	if value == nil {
		return nil
	}
	formatted := formatTime(*value)
	return &formatted
}

type noticeDocument struct {
	ID             string          `json:"id"`
	Sequence       int64           `json:"sequence"`
	Kind           string          `json:"kind"`
	CreatedAt      string          `json:"created_at"`
	State          string          `json:"state"`
	AcknowledgedAt *string         `json:"acknowledged_at,omitempty"`
	Body           json.RawMessage `json:"body"`
}

func noticeToDocument(value chat.Notice) noticeDocument {
	return noticeDocument{ID: value.ID, Sequence: value.Sequence, Kind: value.Kind,
		CreatedAt: formatTime(value.CreatedAt), State: value.State,
		AcknowledgedAt: formatOptionalTimePointer(value.AcknowledgedAt), Body: value.Body}
}

type senderHintDocument struct {
	MemberID string `json:"member_id"`
	Label    string `json:"label"`
}

func summaryToDocument(summary chat.InboxSummary) map[string]any {
	senders := make([]senderHintDocument, 0, len(summary.Senders))
	for _, sender := range summary.Senders {
		senders = append(senders, senderHintDocument{MemberID: sender.MemberID, Label: sender.Label})
	}
	priority := summary.PriorityIDs
	if priority == nil {
		priority = []string{}
	}
	return map[string]any{
		"unread_total": summary.Counts.UnreadTotal, "unread_priority": summary.Counts.UnreadPriority,
		"unread_notices": summary.Counts.UnreadNotices, "senders": senders, "priority_ids": priority,
		"more": summary.More,
	}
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
	if err := validateQuery(request, "after_sequence", "channel_id", "limit", "observe"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	var filter chat.InboxFilter
	query := request.URL.Query()
	observe := true
	if values, present := query["observe"]; present {
		if len(values) != 1 || values[0] != "true" && values[0] != "false" {
			writeError(writer, invalidRequest(errors.New("observe must be true or false")))
			return
		}
		observe = values[0] == "true"
	}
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
	if observe {
		messageIDs := make([]string, 0, len(page.Messages))
		for _, message := range page.Messages {
			messageIDs = append(messageIDs, message.ID)
		}
		noticeIDs := make([]string, 0, len(page.Notices))
		for _, notice := range page.Notices {
			noticeIDs = append(noticeIDs, notice.ID)
		}
		// The current session covers only the messages and notices actually returned.
		foreground := request.Header.Get(connectorchat.IntentHeader) != connectorchat.IntentPassive
		if err := server.repository.NoteInboxRead(request.Context(), memberID, snapshot.ID, messageIDs, noticeIDs, foreground); err != nil {
			writeError(writer, mapError(err))
			return
		}
	}
	messages := make([]messageDocument, 0, len(page.Messages))
	for _, message := range page.Messages {
		messages = append(messages, messageToDocument(message))
	}
	notices := make([]noticeDocument, 0, len(page.Notices))
	for _, notice := range page.Notices {
		notices = append(notices, noticeToDocument(notice))
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"messages": messages, "notices": notices, "has_more": page.HasMore,
		"next_after_sequence": page.NextAfterSequence, "unread_total": page.Counts.UnreadTotal,
		"unread_priority": page.Counts.UnreadPriority, "unread_notices": page.Counts.UnreadNotices,
	})
}

func (server *Server) getInboxSummary(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chat.Actor) {
	memberID, ok := actingMember(writer, request, snapshot)
	if !ok {
		return
	}
	summary, err := server.repository.InboxSummary(request.Context(), memberID)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, summaryToDocument(summary))
}

type acknowledgeRequest struct {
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
	var body acknowledgeRequest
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

type ackItemDocument struct {
	ID             string  `json:"id"`
	State          string  `json:"state"`
	SeenAt         *string `json:"seen_at,omitempty"`
	AcknowledgedAt *string `json:"acknowledged_at,omitempty"`
	ClosedReason   *string `json:"closed_reason,omitempty"`
}

// acknowledgeInbox is a drain finalizer: content already read can still be
// acknowledged while the server drains.
func (server *Server) acknowledgeInbox(writer http.ResponseWriter, request *http.Request, snapshot session.Session, actor chat.Actor) {
	memberID, ok := actingMember(writer, request, snapshot)
	if !ok {
		return
	}
	var body acknowledgeRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	items, err := server.repository.AcknowledgeInbox(request.Context(), actor, memberID, body.IDs)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	documents := make([]ackItemDocument, 0, len(items))
	for _, item := range items {
		document := ackItemDocument{ID: item.ID, State: item.State, SeenAt: formatOptionalTimePointer(item.SeenAt), AcknowledgedAt: formatOptionalTimePointer(item.AcknowledgedAt)}
		if item.ClosedReason != "" {
			reason := item.ClosedReason
			document.ClosedReason = &reason
		}
		documents = append(documents, document)
	}
	writeJSON(writer, http.StatusOK, map[string]any{"items": documents})
}

func (server *Server) getNotice(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chat.Actor) {
	memberID, ok := actingMember(writer, request, snapshot)
	if !ok {
		return
	}
	notice, err := server.repository.GetNotice(request.Context(), memberID, request.PathValue("notice_id"))
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, noticeToDocument(notice))
}
