package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

func workerviewBodyError(w http.ResponseWriter, err error) {
	if errors.Is(err, errBodyTooLarge) {
		writeWorkerAPIError(w, apiError{Status: 413, Code: "content_too_large", Message: "Request body is too large."})
		return
	}
	message := "body is invalid"
	var field *workerFieldError
	if errors.As(err, &field) {
		message = field.Error()
	}
	writeWorkerAPIError(w, apiError{Status: 400, Code: "input_invalid", Message: message})
}
func (server *Server) putWorkerActivity(w http.ResponseWriter, r *http.Request) {
	actor, host, ok := server.workerHostActor(w, r)
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		workerviewBodyError(w, &workerFieldError{field: "query"})
		return
	}
	var body struct {
		Text *string `json:"text"`
	}
	if err := decodeWorkerviewBody(r, &body, "activity", maxRequestBodyBytes); err != nil {
		workerviewBodyError(w, err)
		return
	}
	if err := server.repository.PutWorkerActivity(r.Context(), actor, host, r.PathValue("member_id"), body.Text); err != nil {
		writeWorkerError(w, err)
		return
	}
	w.WriteHeader(204)
}
func (server *Server) getWorkerConversation(w http.ResponseWriter, r *http.Request, _ session.Session, actor chat.Actor) {
	w.Header().Set("Cache-Control", "no-store")
	values, parseErr := parseConversationQuery(r)
	if parseErr != nil {
		values.Invalid = true
	}
	page, err := server.repository.ReadWorkerConversation(r.Context(), actor, r.PathValue("member_id"), values)
	if err != nil {
		writeWorkerError(w, err)
		return
	}
	writeJSON(w, 200, page)
}
func (server *Server) getWorkerAppCommands(w http.ResponseWriter, r *http.Request, _ session.Session, actor chat.Actor) {
	w.Header().Set("Cache-Control", "no-store")
	commands, err := server.repository.WorkerAppCommands(r.Context(), actor, r.PathValue("member_id"))
	if err != nil {
		writeWorkerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"commands": commands})
}

func (server *Server) sendWorkerConversation(w http.ResponseWriter, r *http.Request, _ session.Session, actor chat.Actor) {
	w.Header().Set("Cache-Control", "no-store")
	var body struct {
		Text string `json:"text"`
	}
	err := decodeStrictLimit(r, &body, messageRequestBodyBytes)
	keys := r.Header.Values("Idempotency-Key")
	key := ""
	if len(keys) == 1 {
		key = keys[0]
	}
	result, err := server.repository.SendWorkerConversation(r.Context(), actor, r.PathValue("member_id"), key, body.Text, err != nil || r.URL.RawQuery != "")
	if err != nil {
		var size *chat.ErrMessageTooLarge
		if errors.As(err, &size) {
			writeError(w, mapError(err))
		} else {
			writeWorkerError(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func parseConversationQuery(r *http.Request) (chat.ConversationQuery, error) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	query := chat.ConversationQuery{}
	if err != nil {
		return query, err
	}
	_, b := values["before"]
	_, a := values["after"]
	query.BeforeSet, query.AfterSet = b, a
	query.Before, query.After, query.Both = values.Get("before"), values.Get("after"), b && a
	for name, vs := range values {
		if (name != "before" && name != "after") || len(vs) != 1 {
			query.Invalid = true
		}
	}
	return query, nil
}
func (server *Server) pollConversationReads(w http.ResponseWriter, r *http.Request) {
	actor, host, ok := server.workerHostActor(w, r)
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		workerviewBodyError(w, &workerFieldError{field: "query"})
		return
	}
	reads, err := server.repository.PollConversationReads(r.Context(), actor, host)
	if err != nil {
		writeWorkerError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"reads": reads})
}
func (server *Server) answerConversationRead(w http.ResponseWriter, r *http.Request) {
	actor, host, ok := server.workerHostActor(w, r)
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		workerviewBodyError(w, &workerFieldError{field: "query"})
		return
	}
	var body chat.ConversationAnswer
	if err := decodeConversationAnswer(r, &body); err != nil {
		workerviewBodyError(w, err)
		return
	}
	if err := server.repository.AnswerConversationRead(r.Context(), actor, host, r.PathValue("read_id"), body); err != nil {
		writeWorkerError(w, err)
		return
	}
	w.WriteHeader(204)
}

func decodeConversationAnswer(r *http.Request, body *chat.ConversationAnswer) error {
	var raw json.RawMessage
	if err := decodeStrictLimit(r, &raw, 5<<20); err != nil {
		return err
	}
	if len(raw) > 256<<10 {
		// Catalogs and escaped input replies can exceed the history bound.
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil || len(fields) != 1 {
			return errBodyTooLarge
		}
		if fields["commands"] == nil && fields["sent"] == nil {
			var refusal chat.ConversationReadError
			if json.Unmarshal(fields["error"], &refusal) != nil || refusal.Code != "worker_refused" {
				return errBodyTooLarge
			}
		}
	}
	return validateWorkerviewBody(raw, body, "answer")
}

func decodeWorkerviewBody(r *http.Request, target any, name string, maximum int64) error {
	var raw json.RawMessage
	if err := decodeStrictLimit(r, &raw, maximum); err != nil {
		return err
	}
	return validateWorkerviewBody(raw, target, name)
}

func validateWorkerviewBody(raw json.RawMessage, target any, name string) error {
	schemas, err := workerviewSchemas()
	if err != nil {
		return err
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	if err := schemas[name].Validate(value); err != nil {
		return &workerFieldError{field: "body"}
	}
	return json.Unmarshal(raw, target)
}
