package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

func memberQueryInt(request *http.Request, name string, defaultValue int64) (int64, error) {
	values, ok := request.URL.Query()[name]
	if !ok {
		return defaultValue, nil
	}
	if len(values) != 1 {
		return 0, errors.New(name + " must occur once")
	}
	n, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil || n < 0 || strconv.FormatInt(n, 10) != values[0] {
		return 0, errors.New(name + " must be a nonnegative integer")
	}
	return n, nil
}
func (server *Server) listOwnMessages(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chat.Actor) {
	memberID, ok := server.requireSelfAgent(writer, request, snapshot)
	if !ok {
		return
	}
	if err := validateQuery(request, "after_sequence", "before_sequence", "limit", "order"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	after, err := memberQueryInt(request, "after_sequence", 0)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	var before *int64
	if _, present := request.URL.Query()["before_sequence"]; present {
		value, err := memberQueryInt(request, "before_sequence", 0)
		if err != nil {
			writeError(writer, invalidRequest(err))
			return
		}
		before = &value
	}
	limit, err := memberQueryInt(request, "limit", 50)
	if err != nil || limit < 1 || limit > 100 {
		writeError(writer, invalidRequest(errors.New("limit must be between 1 and 100")))
		return
	}
	order := request.URL.Query()["order"]
	if len(order) > 1 || (len(order) == 1 && order[0] != "newest") {
		writeError(writer, invalidRequest(errors.New("order must be newest or omitted")))
		return
	}
	page, err := server.repository.ListMemberMessages(request.Context(), chat.MemberMessageFilter{Viewer: viewerFromSession(snapshot), MemberID: memberID, AfterSequence: after, BeforeSequence: before, Limit: int(limit), Newest: len(order) == 1})
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	documents := make([]messageDocument, 0, len(page.Messages))
	for _, message := range page.Messages {
		documents = append(documents, messageToDocument(message))
	}
	writeJSON(writer, http.StatusOK, map[string]any{"messages": documents, "has_more": page.HasMore})
}
func (server *Server) getOwnMessagesSummary(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chat.Actor) {
	memberID, ok := server.requireSelfAgent(writer, request, snapshot)
	if !ok {
		return
	}
	if err := validateQuery(request, "after_sequence", "instructions_after"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	after, err := memberQueryInt(request, "after_sequence", 0)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	instructionsAfter, err := memberQueryInt(request, "instructions_after", 0)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	summary, err := server.repository.SummarizeMemberMessages(request.Context(), memberID, after)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	instructions, err := server.repository.InstructionChangesAfter(request.Context(), memberID, instructionsAfter)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, struct {
		chat.MemberMessageSummary
		Instructions chat.InstructionChanges `json:"instructions"`
	}{summary, instructions})
}
