package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
)

// WorkHolds stores the manager's per-episode work holds.
type WorkHolds interface {
	PutWorkHold(context.Context, session.Credential, string, string) (plugins.WorkHold, bool, error)
	DeleteWorkHold(context.Context, session.Credential, string, string) (plugins.WorkHold, error)
	ListWorkHolds(context.Context, session.Credential, string, int, string) (plugins.WorkHoldPage, error)
}

type workHoldDocument struct {
	ServiceID  string  `json:"service_id"`
	HoldID     string  `json:"hold_id"`
	CreatedAt  string  `json:"created_at"`
	ReleasedAt *string `json:"released_at"`
}

func newWorkHoldDocument(hold plugins.WorkHold) workHoldDocument {
	document := workHoldDocument{ServiceID: hold.ServiceID, HoldID: hold.HoldID, CreatedAt: hold.CreatedAt.Format(time.RFC3339Nano)}
	if hold.ReleasedAt != nil {
		released := hold.ReleasedAt.Format(time.RFC3339Nano)
		document.ReleasedAt = &released
	}
	return document
}

func (server *Server) workHoldCredential(writer http.ResponseWriter, request *http.Request, query bool) (session.Credential, bool) {
	writer.Header().Set("Cache-Control", "no-store")
	ready := server.requireReady
	if request.Method == http.MethodDelete {
		ready = server.requireCleanupReady
	}
	if !ready(writer) {
		return "", false
	}
	if !query && request.URL.RawQuery != "" {
		writeError(writer, invalidRequest(errors.New("query parameters are not accepted by this route")))
		return "", false
	}
	if err := requireEmptyBody(request); err != nil {
		writeError(writer, invalidRequest(err))
		return "", false
	}
	if server.workHolds == nil {
		writeError(writer, apiError{Status: http.StatusServiceUnavailable, Code: "service_unavailable", Message: "work holds are unavailable"})
		return "", false
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return "", false
	}
	return credential, true
}

func (server *Server) putWorkHold(writer http.ResponseWriter, request *http.Request) {
	credential, ok := server.workHoldCredential(writer, request, false)
	if !ok {
		return
	}
	hold, created, err := server.workHolds.PutWorkHold(request.Context(), credential, request.PathValue("service_id"), request.PathValue("hold_id"))
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(writer, status, newWorkHoldDocument(hold))
}

func (server *Server) deleteWorkHold(writer http.ResponseWriter, request *http.Request) {
	credential, ok := server.workHoldCredential(writer, request, false)
	if !ok {
		return
	}
	hold, err := server.workHolds.DeleteWorkHold(request.Context(), credential, request.PathValue("service_id"), request.PathValue("hold_id"))
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	writeJSON(writer, http.StatusOK, newWorkHoldDocument(hold))
}

func (server *Server) listWorkHolds(writer http.ResponseWriter, request *http.Request) {
	credential, ok := server.workHoldCredential(writer, request, true)
	if !ok {
		return
	}
	query := request.URL.Query()
	for name := range query {
		if name != "limit" && name != "after" {
			writeError(writer, invalidRequest(errors.New("unknown query parameter "+name)))
			return
		}
	}
	limit := 0
	if values := query["limit"]; len(values) != 0 {
		parsed, err := strconv.Atoi(values[0])
		if err != nil || len(values) != 1 || parsed < 1 || parsed > plugins.MaxWorkHoldPageLimit {
			writeError(writer, invalidRequest(errors.New("limit must be between 1 and 500")))
			return
		}
		limit = parsed
	}
	if values := query["after"]; len(values) > 1 || (len(values) == 1 && values[0] == "") {
		writeError(writer, invalidRequest(errors.New("after must be one cursor")))
		return
	}
	page, err := server.workHolds.ListWorkHolds(request.Context(), credential, request.PathValue("service_id"), limit, query.Get("after"))
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	holds := make([]workHoldDocument, 0, len(page.Holds))
	for _, hold := range page.Holds {
		holds = append(holds, newWorkHoldDocument(hold))
	}
	var next *string
	if page.NextCursor != "" {
		next = &page.NextCursor
	}
	writeJSON(writer, http.StatusOK, map[string]any{"work_holds": holds, "next_cursor": next})
}
