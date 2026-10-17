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

func requestQuery(request *http.Request, allowed ...string) (url.Values, error) {
	query, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil {
		return nil, err
	}
	for name, values := range query {
		known := false
		for _, key := range allowed {
			known = known || name == key
		}
		if !known || len(values) != 1 {
			return nil, errors.New("unknown or duplicate query parameter: " + name)
		}
	}
	return query, nil
}

// cleanupServiceActor is deliberately service-only. Renewing a service lease
// does not create a hold or give a retired binding ordinary effect authority.
func (server *Server) cleanupServiceActor(writer http.ResponseWriter, request *http.Request, query bool) (chat.ManagedServiceActor, session.Session, bool) {
	writer.Header().Set("Cache-Control", "no-store")
	if !server.requireCleanupReady(writer) {
		return chat.ManagedServiceActor{}, session.Session{}, false
	}
	if !query && request.URL.RawQuery != "" {
		writeError(writer, invalidRequest(errors.New("query parameters are not accepted by this route")))
		return chat.ManagedServiceActor{}, session.Session{}, false
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return chat.ManagedServiceActor{}, session.Session{}, false
	}
	if server.serviceAuthentication == nil {
		writeServiceDirectoryUnavailable(writer)
		return chat.ManagedServiceActor{}, session.Session{}, false
	}
	auth, err := server.serviceAuthentication.AuthenticateServiceFinalizer(request.Context(), credential)
	if err != nil {
		writeError(writer, mapPluginError(err))
		return chat.ManagedServiceActor{}, session.Session{}, false
	}
	if auth.PluginID != "teamup.session-manager" {
		writeError(writer, mapError(chat.ErrForbidden))
		return chat.ManagedServiceActor{}, session.Session{}, false
	}
	return chat.ManagedServiceActor{SessionID: auth.Session.ID, ServerInstanceID: auth.Session.ServerInstanceID,
		ServiceID: auth.ServiceID, PluginID: auth.PluginID, EnablementRevision: auth.EnablementRevision}, auth.Session, true
}

func (server *Server) listServiceControls(writer http.ResponseWriter, request *http.Request) {
	actor, auth, ok := server.cleanupServiceActor(writer, request, true)
	if !ok {
		return
	}
	if err := requireEmptyBody(request); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	query, err := requestQuery(request, "limit", "after")
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	limit := 100
	if values, present := query["limit"]; present {
		limit, err = strconv.Atoi(values[0])
		if err != nil || limit < 1 || limit > 100 {
			writeError(writer, invalidRequest(errors.New("limit must be between 1 and 100")))
			return
		}
	}
	after := query.Get("after")
	if values, present := query["after"]; present && (values[0] == "" || identity.Validate(after, "ctl") != nil) {
		writeError(writer, invalidRequest(errors.New("after must be a control ID")))
		return
	}
	page, err := server.repository.ListServiceControls(request.Context(), actor, limit, after)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	setExpiryHeader(writer, auth)
	writeJSON(writer, http.StatusOK, page)
}

func (server *Server) serviceControlAction(writer http.ResponseWriter, request *http.Request) {
	actor, auth, ok := server.cleanupServiceActor(writer, request, false)
	if !ok {
		return
	}
	id, action, found := strings.Cut(request.PathValue("control_action"), ":")
	if !found || (action != "consume" && action != "report-result") {
		writeError(writer, mapError(chat.ErrNotFound))
		return
	}
	if identity.Validate(id, "ctl") != nil {
		writeError(writer, invalidRequest(errors.New("invalid control ID")))
		return
	}
	var result any
	var err error
	if action == "consume" {
		var body chat.ServiceControlHandover
		if err = decodeStrict(request, &body); err != nil || body.ObligationID == "" || body.ObligationRevision < 1 || body.HoldID == "" {
			if err == nil {
				err = errors.New("obligation_id, obligation_revision and hold_id are required")
			}
			writeError(writer, invalidRequest(err))
			return
		}
		result, err = server.repository.ConsumeServiceControl(request.Context(), actor, id, body)
	} else {
		// Pointers keep required zero/null values distinct from omitted fields.
		var body struct {
			ControllerProcess string `json:"controller_process"`
			NativeSession     *struct {
				State     string          `json:"state"`
				Namespace json.RawMessage `json:"subject_namespace"`
				Value     json.RawMessage `json:"subject_value"`
			} `json:"native_session"`
			Deletion string `json:"deletion"`
			Creators *struct {
				State string `json:"state"`
				Count *int64 `json:"count"`
			} `json:"creators"`
		}
		if err = decodeStrict(request, &body); err != nil {
			writeError(writer, invalidRequest(err))
			return
		}
		if body.NativeSession == nil || body.Creators == nil || body.Creators.Count == nil {
			writeError(writer, invalidRequest(errors.New("native_session and creators with count are required")))
			return
		}
		var namespace, value *string
		if len(body.NativeSession.Namespace) == 0 || len(body.NativeSession.Value) == 0 ||
			json.Unmarshal(body.NativeSession.Namespace, &namespace) != nil || json.Unmarshal(body.NativeSession.Value, &value) != nil {
			writeError(writer, invalidRequest(errors.New("native identity fields must be explicit strings or null")))
			return
		}
		result, err = server.repository.ReportServiceControlResult(request.Context(), actor, id, chat.ServiceControlSummary{
			ControllerProcess: body.ControllerProcess, Deletion: body.Deletion,
			NativeSession: chat.CleanupNativeSession{State: body.NativeSession.State, SubjectNamespace: namespace, SubjectValue: value},
			Creators:      chat.CleanupCreators{State: body.Creators.State, Count: *body.Creators.Count},
		})
	}
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	setExpiryHeader(writer, auth)
	writeJSON(writer, http.StatusOK, result)
}

func (server *Server) retireServiceBinding(writer http.ResponseWriter, request *http.Request) {
	actor, auth, ok := server.cleanupServiceActor(writer, request, false)
	if !ok {
		return
	}
	id, found := strings.CutSuffix(request.PathValue("binding_action"), ":retire")
	if !found {
		writeError(writer, mapError(chat.ErrNotFound))
		return
	}
	if err := requireEmptyBody(request); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	result, err := server.repository.RetireServiceBinding(request.Context(), actor, id)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	setExpiryHeader(writer, auth)
	writeJSON(writer, http.StatusOK, result)
}
