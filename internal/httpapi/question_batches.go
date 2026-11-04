package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

// parseSendQuestionBatch decodes a send's optional question_batch strictly.
// Absent or null means no batch.
func parseSendQuestionBatch(raw json.RawMessage) (*chat.QuestionBatchSpec, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	return chat.ParseQuestionBatch(raw)
}

// submitQuestionBatch saves the answerer's complete answers. Its body is
// bounded like a send's, since the answers share max_message_bytes.
func (server *Server) submitQuestionBatch(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	key, err := idempotencyKey(request.Header)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	var body json.RawMessage
	if err := decodeStrictLimit(request, &body, messageRequestBodyBytes); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	answers, err := chat.ParseQuestionAnswers(body)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	result, err := server.repository.SubmitQuestionBatch(request.Context(), actor, request.PathValue("message_id"), key, answers)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, questionBatchResultDocument(result))
}

// withdrawQuestionBatch closes the asker's open batch. Its body is exactly {}.
func (server *Server) withdrawQuestionBatch(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	key, err := idempotencyKey(request.Header)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	// The body is exactly {}: a pointer tells null apart from an object.
	var body *struct{}
	if err := decodeStrictLimit(request, &body, maxRequestBodyBytes); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body == nil {
		writeError(writer, invalidRequest(errors.New("withdraw body must be {}")))
		return
	}
	result, err := server.repository.WithdrawQuestionBatch(request.Context(), actor, request.PathValue("message_id"), key)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, questionBatchResultDocument(result))
}

func questionBatchResultDocument(result chat.QuestionBatchResult) map[string]any {
	document := map[string]any{"message_id": result.MessageID, "state": result.State, "sequence": result.Sequence}
	if result.State == chat.QuestionBatchAnswered {
		document["reply_status"] = result.ReplyStatus
		var reply any
		if result.ReplyMessageID != "" {
			reply = result.ReplyMessageID
		}
		document["reply_message_id"] = reply
	}
	return document
}

// listQuestionBatches pages the acting member's own answerer queue.
func (server *Server) listQuestionBatches(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chat.Actor) {
	memberID, ok := actingMember(writer, request, snapshot)
	if !ok {
		return
	}
	if err := validateQuery(request, "state", "after_sequence", "before_sequence", "limit"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	query := request.URL.Query()
	if query.Has("after_sequence") && query.Has("before_sequence") {
		writeError(writer, invalidRequest(errors.New("Use after_sequence or before_sequence, not both.")))
		return
	}
	filter := chat.QuestionBatchFilter{Viewer: viewerFromSession(snapshot), AnswererMemberID: memberID, State: query.Get("state")}
	if value := query.Get("after_sequence"); value != "" {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			writeError(writer, invalidRequest(errors.New("after_sequence must be an integer")))
			return
		}
		filter.AfterSequence = parsed
	}
	if value := query.Get("before_sequence"); value != "" {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil || parsed < 1 {
			writeError(writer, invalidRequest(errors.New("before_sequence must be an integer of at least 1")))
			return
		}
		filter.BeforeSequence = parsed
	}
	if value := query.Get("limit"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil {
			writeError(writer, invalidRequest(errors.New("limit must be an integer")))
			return
		}
		filter.Limit = parsed
	}
	page, err := server.repository.ListQuestionBatches(request.Context(), filter)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	items := make([]messageDocument, 0, len(page.Items))
	for _, item := range page.Items {
		items = append(items, messageToDocument(item))
	}
	body := map[string]any{"items": items, "next_after_sequence": page.NextAfterSequence,
		"has_more": page.HasMore, "total": page.Total}
	if filter.BeforeSequence != 0 {
		body["next_before_sequence"] = page.NextBeforeSequence
	}
	writeJSON(writer, http.StatusOK, body)
}
