package httpapi

import (
	"bytes"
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
	if action == "report-result" {
		server.reportControlCleanup(writer, request, actor, auth, id)
		return
	}
	var body chat.ServiceControlHandover
	if err := decodeStrict(request, &body); err != nil || body.ObligationID == "" || body.ObligationRevision < 1 || body.HoldID == "" {
		if err == nil {
			err = errors.New("obligation_id, obligation_revision and hold_id are required")
		}
		writeError(writer, invalidRequest(err))
		return
	}
	result, err := server.repository.ConsumeServiceControl(request.Context(), actor, id, body)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	setExpiryHeader(writer, auth)
	writeJSON(writer, http.StatusOK, result)
}

// present is an optional field that, when it appears, must carry a value: an
// explicit null is an error, not an absent field.
type present[T any] struct {
	set   bool
	value T
}

func (field *present[T]) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errors.New("an optional field is either omitted or has a value, never null")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&field.value); err != nil {
		return err
	}
	field.set = true
	return nil
}

func (field present[T]) pointer() *T {
	if !field.set {
		return nil
	}
	return &field.value
}

// reportControlCleanup decodes the one control cleanup report. Every field is
// required unless the wire marks it optional; a field the wire does not call
// for is an error, which is why optional fields are pointers.
func (server *Server) reportControlCleanup(writer http.ResponseWriter, request *http.Request, actor chat.ManagedServiceActor, auth session.Session, controlID string) {
	var body struct {
		ReportKey *string `json:"report_key"`
		Revision  *int64  `json:"revision"`
		Kind      *string `json:"kind"`
		Outcome   *string `json:"outcome"`
		Links     *[]struct {
			Resource    *string         `json:"resource"`
			ResourceID  *string         `json:"resource_id"`
			Action      *string         `json:"action"`
			Disposition *string         `json:"disposition"`
			ItemState   present[string] `json:"item_state"`
			Reason      present[string] `json:"reason"`
			Subject     present[struct {
				Namespace *string `json:"namespace"`
				Value     *string `json:"value"`
			}] `json:"subject"`
		} `json:"links"`
	}
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body.ReportKey == nil || body.Revision == nil || body.Kind == nil || body.Outcome == nil || body.Links == nil {
		writeError(writer, invalidRequest(errors.New("report_key, revision, kind, outcome and links are required")))
		return
	}
	report := chat.ControlCleanupReport{ReportKey: *body.ReportKey, Revision: *body.Revision, Kind: *body.Kind, Outcome: *body.Outcome, Links: []chat.CleanupLink{}}
	for _, link := range *body.Links {
		if link.Resource == nil || link.ResourceID == nil || link.Action == nil || link.Disposition == nil {
			writeError(writer, invalidRequest(errors.New("each link requires resource, resource_id, action and disposition")))
			return
		}
		converted := chat.CleanupLink{Resource: *link.Resource, ResourceID: *link.ResourceID, Action: *link.Action, Disposition: *link.Disposition,
			ItemState: link.ItemState.pointer(), Reason: link.Reason.pointer()}
		if link.Subject.set {
			if link.Subject.value.Namespace == nil || link.Subject.value.Value == nil {
				writeError(writer, invalidRequest(errors.New("subject requires namespace and value")))
				return
			}
			converted.Subject = &chat.CleanupSubject{Namespace: *link.Subject.value.Namespace, Value: *link.Subject.value.Value}
		}
		report.Links = append(report.Links, converted)
	}
	result, err := server.repository.ReportControlCleanup(request.Context(), actor, controlID, report)
	if err != nil {
		mapped := mapError(err)
		if errors.Is(err, chat.ErrControlReportConflict) {
			mapped = apiError{Status: http.StatusConflict, Code: "resource_conflict", Message: "a different cleanup result is recorded for this revision"}
			writeReportError(writer, mapped, map[string]string{"report_key": result.Report.ReportKey, "application": "conflict_recorded"})
			return
		}
		writeError(writer, mapped)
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
