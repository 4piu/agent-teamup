package httpapi

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

const (
	maxBatchMessageIDs = 100
	maxBatchListLength = 4000
)

var errBatchMessageIDs = errors.New("message_ids must name 1 to 100 distinct message IDs.")

func (server *Server) batchGetMessages(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chat.Actor) {
	ids, err := batchMessageIDs(request.URL.RawQuery)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	messages, missing, err := server.repository.BatchGetMessagesFor(request.Context(), viewerFromSession(snapshot), ids)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	documents := make([]messageDocument, 0, len(messages))
	for _, message := range messages {
		documents = append(documents, messageToDocument(message))
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"messages": documents, "missing_message_ids": missing,
	})
}

func batchMessageIDs(rawQuery string) ([]string, error) {
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return nil, errBatchMessageIDs
	}
	if err := validateQueryValues(query, "message_ids"); err != nil {
		return nil, err
	}
	value := query.Get("message_ids")
	if value == "" || !utf8.ValidString(value) || utf8.RuneCountInString(value) > maxBatchListLength {
		return nil, errBatchMessageIDs
	}
	ids := strings.Split(value, ",")
	if len(ids) > maxBatchMessageIDs {
		return nil, errBatchMessageIDs
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, duplicate := seen[id]; id == "" || duplicate {
			return nil, errBatchMessageIDs
		}
		seen[id] = struct{}{}
	}
	return ids, nil
}
