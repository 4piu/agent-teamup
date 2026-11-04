package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
)

func hostRef(info plugins.HostInfo) chat.HostRef {
	ref := chat.HostRef{HostID: info.ServiceID, Adapters: make(map[string]string, len(info.Adapters))}
	for _, adapter := range info.Adapters {
		ref.Adapters[adapter.AdapterID] = adapter.SubjectNamespace
	}
	return ref
}

func writeWorkerError(writer http.ResponseWriter, err error) {
	var worker *chat.WorkerError
	value := mapError(err)
	if errors.As(err, &worker) {
		value = apiError{Status: worker.Status, Code: worker.Code, Message: worker.Message}
	}
	writeWorkerAPIError(writer, value)
}

func writeWorkerAPIError(writer http.ResponseWriter, value apiError) {
	writeJSON(writer, value.Status, map[string]any{"error": map[string]any{"code": value.Code, "message": value.Message}})
}

func workerBodyError(writer http.ResponseWriter, err error) {
	if errors.Is(err, errBodyTooLarge) {
		writeWorkerAPIError(writer, invalidRequest(err))
		return
	}
	var field *workerFieldError
	message := "body is invalid"
	if errors.As(err, &field) {
		message = field.Error()
	}
	writeWorkerAPIError(writer, apiError{Status: http.StatusBadRequest, Code: "invalid_request", Message: message})
}

func (server *Server) workerHostActor(writer http.ResponseWriter, request *http.Request) (chat.Actor, chat.HostRef, bool) {
	writer.Header().Set("Cache-Control", "no-store")
	if !server.requireReady(writer) {
		return chat.Actor{}, chat.HostRef{}, false
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeWorkerError(writer, err)
		return chat.Actor{}, chat.HostRef{}, false
	}
	if server.serviceAuthentication == nil || server.hostDirectory == nil {
		writeWorkerAPIError(writer, apiError{Status: 403, Code: "not_a_host", Message: "Only a worker host can send this."})
		return chat.Actor{}, chat.HostRef{}, false
	}
	service, err := server.serviceAuthentication.AuthenticateService(request.Context(), credential)
	if err != nil {
		writeWorkerAPIError(writer, mapPluginError(err))
		return chat.Actor{}, chat.HostRef{}, false
	}
	info, ok := server.hostDirectory.HostBySession(service.Session.ID)
	if !ok {
		writeWorkerAPIError(writer, apiError{Status: 403, Code: "not_a_host", Message: "Only a worker host can send this."})
		return chat.Actor{}, chat.HostRef{}, false
	}
	setExpiryHeader(writer, service.Session)
	return chat.Actor{Role: session.RoleService, SessionID: service.Session.ID, ServiceID: info.ServiceID}, hostRef(info), true
}

func (server *Server) putHostReport(writer http.ResponseWriter, request *http.Request) {
	actor, host, ok := server.workerHostActor(writer, request)
	if !ok {
		return
	}
	if request.URL.RawQuery != "" {
		workerBodyError(writer, &workerFieldError{field: "query"})
		return
	}
	var body chat.CapabilityReport
	if err := decodeWorkerBody(request, &body, "CapabilityReport"); err != nil {
		workerBodyError(writer, err)
		return
	}
	if err := server.repository.PutHostReport(request.Context(), actor, host, body); err != nil {
		writeWorkerError(writer, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (server *Server) putWorkerReport(writer http.ResponseWriter, request *http.Request) {
	actor, host, ok := server.workerHostActor(writer, request)
	if !ok {
		return
	}
	if request.URL.RawQuery != "" {
		workerBodyError(writer, &workerFieldError{field: "query"})
		return
	}
	memberID := request.PathValue("member_id")
	if identity.Validate(memberID, "mem") != nil {
		workerBodyError(writer, &workerFieldError{field: "member_id"})
		return
	}
	var body chat.WorkerReport
	if err := decodeWorkerBody(request, &body, "WorkerReport"); err != nil {
		workerBodyError(writer, err)
		return
	}
	if err := server.repository.PutWorkerReport(request.Context(), actor, host, memberID, body); err != nil {
		writeWorkerError(writer, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (server *Server) listHosts(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	writer.Header().Set("Cache-Control", "no-store")
	var infos []plugins.HostInfo
	if server.hostDirectory != nil {
		infos = server.hostDirectory.ConnectedHosts()
	}
	refs := make([]chat.HostRef, len(infos))
	for i, info := range infos {
		refs[i] = hostRef(info)
	}
	reports, err := server.repository.HostReports(request.Context(), refs)
	if err != nil {
		writeWorkerError(writer, err)
		return
	}
	type hostDocument struct {
		HostID      string                 `json:"host_id"`
		DisplayName string                 `json:"display_name"`
		Report      *chat.CapabilityReport `json:"report"`
		ReportedAt  *time.Time             `json:"reported_at"`
	}
	hosts := make([]hostDocument, 0, len(infos))
	for _, info := range infos {
		record := reports[info.ServiceID]
		hosts = append(hosts, hostDocument{info.ServiceID, info.DisplayName, record.Report, record.ReportedAt})
	}
	writeJSON(writer, http.StatusOK, map[string]any{"hosts": hosts})
}

// refreshHostCandidates asks a connected host to read its conversation lists
// now (SCALEHOST R-7).
func (server *Server) refreshHostCandidates(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	writer.Header().Set("Cache-Control", "no-store")
	if !server.workerCaller(writer, request, actor, false) {
		return
	}
	if !workerNoQuery(writer, request) {
		return
	}
	if request.ContentLength > 0 || request.ContentLength < 0 && !emptyBody(request) {
		workerBodyError(writer, errors.New("body"))
		return
	}
	hostID := request.PathValue("host_id")
	name, connected := hostID, false
	if server.hostDirectory != nil {
		for _, info := range server.hostDirectory.ConnectedHosts() {
			if info.ServiceID == hostID {
				connected = true
			}
		}
		if info, ok := server.hostDirectory.Host(hostID); ok {
			name = info.DisplayName
		}
	}
	if err := server.repository.RequestHostCandidates(request.Context(), actor, hostID, name, connected); err != nil {
		writeWorkerError(writer, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func emptyBody(request *http.Request) bool {
	var one [1]byte
	if request.Body == nil {
		return true
	}
	n, _ := request.Body.Read(one[:])
	return n == 0
}
