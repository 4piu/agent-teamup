package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
)

// Refuse non-controlling callers before inspecting any request fields. The
// open-set route deliberately returns an empty page for the same caller.
func (server *Server) workerCaller(writer http.ResponseWriter, request *http.Request, actor chat.Actor, open bool) bool {
	if err := server.repository.AuthorizeWorkerCommands(request.Context(), actor); err != nil {
		var refusal *chat.WorkerError
		if open && errors.As(err, &refusal) && refusal.Status == http.StatusForbidden {
			writeJSON(writer, http.StatusOK, chat.OpenCommandPage{Items: []chat.OpenCommand{}})
		} else {
			writeWorkerError(writer, err)
		}
		return false
	}
	return true
}

func workerNoQuery(writer http.ResponseWriter, request *http.Request) bool {
	if request.URL.RawQuery != "" {
		workerBodyError(writer, &workerFieldError{field: "query"})
		return false
	}
	return true
}

func workerMemberID(writer http.ResponseWriter, request *http.Request) (string, bool) {
	id := request.PathValue("member_id")
	if identity.Validate(id, "mem") != nil {
		workerBodyError(writer, &workerFieldError{field: "member_id"})
		return "", false
	}
	return id, true
}

func (server *Server) createWorker(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	if !server.workerCaller(writer, request, actor, false) {
		return
	}
	if !workerNoQuery(writer, request) {
		return
	}
	var body chat.CreateWorkerRequest
	if err := decodeWorkerBody(request, &body, "CreateWorkerRequest"); err != nil {
		workerBodyError(writer, err)
		return
	}
	// The schema defines the two shapes; enforce the kind/shape correspondence.
	var args map[string]json.RawMessage
	_ = json.Unmarshal(body.Args, &args)
	_, existing := args["conversation"]
	if (body.Kind == "add_existing") != existing {
		workerBodyError(writer, &workerFieldError{field: "args"})
		return
	}
	var selection struct {
		Host     string `json:"host"`
		Template string `json:"template"`
	}
	_ = json.Unmarshal(body.Args, &selection)
	admission := chat.WorkerAdmission{}
	if server.hostDirectory != nil {
		for _, info := range server.hostDirectory.ConnectedHosts() {
			admission.ConnectedHosts = append(admission.ConnectedHosts, hostRef(info))
		}
		if info, ok := server.hostDirectory.Host(selection.Host); ok {
			admission.Host = hostRef(info)
			admission.HostName = info.DisplayName
		}
	}
	if server.config != nil {
		var templates map[string]struct {
			Adapter string `json:"adapter"`
		}
		if raw := server.config.Document(request.Context(), "").Templates; len(raw) > 0 {
			if err := json.Unmarshal(raw, &templates); err != nil {
				writeWorkerError(writer, err)
				return
			}
		}
		admission.TemplateAdapter = templates[selection.Template].Adapter
	}
	result, err := server.repository.CreateWorker(request.Context(), actor, body, admission)
	if err != nil {
		writeWorkerError(writer, err)
		return
	}
	writeJSON(writer, http.StatusCreated, result)
}

func (server *Server) createWorkerCommand(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	if !server.workerCaller(writer, request, actor, false) {
		return
	}
	if !workerNoQuery(writer, request) {
		return
	}
	memberID, ok := workerMemberID(writer, request)
	if !ok {
		return
	}
	var body chat.WorkerCommandRequest
	if err := decodeWorkerBody(request, &body, "WorkerCommandRequest"); err != nil {
		workerBodyError(writer, err)
		return
	}
	var args map[string]json.RawMessage
	_ = json.Unmarshal(body.Args, &args)
	switch body.Kind {
	case "change_autocompact":
		if len(args) != 1 || args["autocompact"] == nil {
			workerBodyError(writer, &workerFieldError{field: "args"})
			return
		}
	case "change_model":
		if len(args) != 2 || args["model"] == nil || args["effort"] == nil {
			workerBodyError(writer, &workerFieldError{field: "args"})
			return
		}
	case "remove":
		if len(args) != 1 || args["conversation"] == nil {
			workerBodyError(writer, &workerFieldError{field: "args"})
			return
		}
	default:
		if len(args) != 0 {
			workerBodyError(writer, &workerFieldError{field: "args"})
			return
		}
	}
	result, err := server.repository.CreateWorkerCommand(request.Context(), actor, memberID, body)
	if err != nil {
		writeWorkerError(writer, err)
		return
	}
	writeJSON(writer, http.StatusCreated, result)
}

// Invalid known query values are passed to chat, preserving D-R47's role and
// history-member precedence. Unknown query fields remain shape errors.
func workerCommandQuery(request *http.Request) (int, string, error) {
	values, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil {
		return 0, "", &workerFieldError{field: "query"}
	}
	for key := range values {
		if key != "limit" && key != "before" {
			return 0, "", &workerFieldError{field: key}
		}
	}
	limit := 50
	if items, ok := values["limit"]; ok {
		limit = -1
		if len(items) == 1 {
			if parsed, err := strconv.Atoi(items[0]); err == nil {
				limit = parsed
			}
		}
	}
	before := ""
	if items, ok := values["before"]; ok {
		before = "invalid"
		if len(items) == 1 && items[0] != "" {
			before = items[0]
		}
	}
	return limit, before, nil
}

func (server *Server) listWorkerCommands(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	if !server.workerCaller(writer, request, actor, false) {
		return
	}
	memberID, ok := workerMemberID(writer, request)
	if !ok {
		return
	}
	limit, before, err := workerCommandQuery(request)
	if err != nil {
		workerBodyError(writer, err)
		return
	}
	page, err := server.repository.ListWorkerCommands(request.Context(), actor, memberID, limit, before)
	if err != nil {
		writeWorkerError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, page)
}

func (server *Server) listOpenWorkerCommands(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	if !server.workerCaller(writer, request, actor, true) {
		return
	}
	limit, before, err := workerCommandQuery(request)
	if err != nil {
		workerBodyError(writer, err)
		return
	}
	page, err := server.repository.ListOpenWorkerCommands(request.Context(), actor, limit, before)
	if err != nil {
		writeWorkerError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, page)
}

func (server *Server) getWorkerCommand(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	if !server.workerCaller(writer, request, actor, false) {
		return
	}
	if !workerNoQuery(writer, request) {
		return
	}
	memberID, ok := workerMemberID(writer, request)
	if !ok {
		return
	}
	commandID := request.PathValue("command_id")
	if identity.Validate(commandID, "cmd") != nil {
		workerBodyError(writer, &workerFieldError{field: "command_id"})
		return
	}
	command, err := server.repository.GetWorkerCommand(request.Context(), actor, memberID, commandID)
	if err != nil {
		writeWorkerError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, command)
}

func parseWorkerQuery(request *http.Request, allowed ...string) (map[string]string, error) {
	// URL.Query silently discards invalid escapes; ParseQuery must report them.
	query, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil {
		return nil, &workerFieldError{field: "query"}
	}
	values := map[string]string{}
	for key, items := range query {
		known := false
		for _, name := range allowed {
			known = known || name == key
		}
		if !known || len(items) != 1 {
			return nil, &workerFieldError{field: key}
		}
		values[key] = items[0]
	}
	return values, nil
}

func (server *Server) listHostCommands(writer http.ResponseWriter, request *http.Request) {
	actor, host, ok := server.workerHostActor(writer, request)
	if !ok {
		return
	}
	values, err := parseWorkerQuery(request, "state")
	if err != nil {
		workerBodyError(writer, err)
		return
	}
	if values["state"] != "pending" {
		workerBodyError(writer, &workerFieldError{field: "state"})
		return
	}
	items, err := server.repository.ListPendingHostCommands(request.Context(), actor, host)
	if err != nil {
		writeWorkerError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"items": items})
}

func (server *Server) postWorkerResult(writer http.ResponseWriter, request *http.Request) {
	actor, host, ok := server.workerHostActor(writer, request)
	if !ok {
		return
	}
	if !workerNoQuery(writer, request) {
		return
	}
	action := request.PathValue("command_action")
	commandID, verb, found := strings.Cut(action, ":")
	if !found || verb != "result" || identity.Validate(commandID, "cmd") != nil {
		workerBodyError(writer, &workerFieldError{field: "command_id"})
		return
	}
	var body chat.WorkerCommandResult
	if err := decodeWorkerBody(request, &body, "CommandResult"); err != nil {
		workerBodyError(writer, err)
		return
	}
	if body.Text == "" && body.Outcome != "done" {
		workerBodyError(writer, &workerFieldError{field: "text"})
		return
	}
	if err := server.repository.ApplyWorkerResult(request.Context(), actor, host, commandID, body); err != nil {
		writeWorkerError(writer, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}
