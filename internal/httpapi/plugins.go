package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
)

// PluginAdministration is the narrow project-scoped configuration and
// exact-owned-process surface exposed by the public API.
type PluginAdministration interface {
	Statuses(context.Context) ([]plugins.PluginStatus, error)
	Status(context.Context, string) (plugins.PluginStatus, error)
	Enable(context.Context, session.Session, string, plugins.EnableRequest) (plugins.EnablementResult, error)
	Disable(context.Context, session.Session, string) (plugins.EnablementResult, error)
	Run(context.Context, session.Session, string) (plugins.ProcessStatus, error)
	Stop(context.Context, session.Session, string) (plugins.ProcessStatus, error)
	Restart(context.Context, session.Session, string) (plugins.ProcessStatus, error)
}

func (server *Server) listPlugins(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chatActor) {
	if !requirePluginOperator(writer, snapshot) {
		return
	}
	if err := requireEmptyBody(request); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if server.pluginAdministration == nil {
		writePluginAdministrationUnavailable(writer)
		return
	}
	statuses, err := server.pluginAdministration.Statuses(request.Context())
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"plugins": statuses})
}

func (server *Server) getPlugin(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chatActor) {
	if !requirePluginOperator(writer, snapshot) {
		return
	}
	if err := requireEmptyBody(request); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	pluginID := request.PathValue("plugin_id")
	if err := plugins.ValidatePluginID(pluginID); err != nil {
		writeError(writer, invalidRequest(errors.New("invalid plugin ID")))
		return
	}
	server.writePluginStatus(writer, request, pluginID)
}

type pluginEnablementRequest struct {
	ExpectedRevision        *int64                    `json:"expected_revision"`
	ApprovedPermissions     *[]plugins.Permission     `json:"approved_permissions"`
	ApprovedManagedAdapters *[]plugins.ManagedAdapter `json:"approved_managed_adapters"`
}

func (server *Server) putPluginEnablement(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chatActor) {
	if !requirePluginOperator(writer, snapshot) {
		return
	}
	pluginID := request.PathValue("plugin_id")
	if err := plugins.ValidatePluginID(pluginID); err != nil {
		writeError(writer, invalidRequest(errors.New("invalid plugin ID")))
		return
	}
	var body pluginEnablementRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body.ExpectedRevision == nil || *body.ExpectedRevision < 0 || body.ApprovedPermissions == nil || body.ApprovedManagedAdapters == nil {
		writeError(writer, invalidRequest(errors.New("expected_revision, approved_permissions, and approved_managed_adapters are required")))
		return
	}
	if server.pluginAdministration == nil {
		writePluginAdministrationUnavailable(writer)
		return
	}
	result, err := server.pluginAdministration.Enable(request.Context(), snapshot, pluginID, plugins.EnableRequest{
		ExpectedRevision:        *body.ExpectedRevision,
		ApprovedPermissions:     *body.ApprovedPermissions,
		ApprovedManagedAdapters: *body.ApprovedManagedAdapters,
	})
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	status, err := server.pluginAdministration.Status(request.Context(), result.Enablement.PluginID)
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"changed": result.Changed, "plugin": status, "start_failure": result.StartFailure})
}

func (server *Server) pluginAction(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chatActor) {
	if !requirePluginOperator(writer, snapshot) {
		return
	}
	value := request.PathValue("plugin_action")
	index := strings.LastIndexByte(value, ':')
	if index <= 0 {
		writeError(writer, apiError{Status: http.StatusNotFound, Code: "not_found", Message: "resource was not found"})
		return
	}
	if err := requireEmptyBody(request); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if server.pluginAdministration == nil {
		writePluginAdministrationUnavailable(writer)
		return
	}
	pluginID := value[:index]
	if err := plugins.ValidatePluginID(pluginID); err != nil {
		writeError(writer, invalidRequest(errors.New("invalid plugin ID")))
		return
	}
	action := value[index+1:]
	if action == "disable" {
		result, err := server.pluginAdministration.Disable(request.Context(), snapshot, pluginID)
		if err != nil {
			writeError(writer, mapPluginError(err))
			return
		}
		status, err := server.pluginAdministration.Status(request.Context(), result.Enablement.PluginID)
		if err != nil {
			writeError(writer, mapPluginError(err))
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"changed": result.Changed, "plugin": status})
		return
	}
	var process plugins.ProcessStatus
	var err error
	switch action {
	case "run":
		server.onForegroundChanged(1)
		defer server.onForegroundChanged(-1)
		process, err = server.pluginAdministration.Run(request.Context(), snapshot, pluginID)
	case "stop":
		process, err = server.pluginAdministration.Stop(request.Context(), snapshot, pluginID)
	case "restart":
		process, err = server.pluginAdministration.Restart(request.Context(), snapshot, pluginID)
	default:
		writeError(writer, apiError{Status: http.StatusNotFound, Code: "not_found", Message: "resource was not found"})
		return
	}
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	status, err := server.pluginAdministration.Status(request.Context(), pluginID)
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"plugin": status, "process": process})
}

func (server *Server) writePluginStatus(writer http.ResponseWriter, request *http.Request, pluginID string) {
	if server.pluginAdministration == nil {
		writePluginAdministrationUnavailable(writer)
		return
	}
	status, err := server.pluginAdministration.Status(request.Context(), pluginID)
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"plugin": status})
}

func requirePluginOperator(writer http.ResponseWriter, snapshot session.Session) bool {
	if snapshot.Role == session.RoleOperator {
		return true
	}
	writeError(writer, apiError{Status: http.StatusForbidden, Code: "forbidden", Message: "operation is not authorized"})
	return false
}

func writePluginAdministrationUnavailable(writer http.ResponseWriter) {
	writeError(writer, apiError{Status: http.StatusServiceUnavailable, Code: "plugin_unavailable", Message: "plugin administration is unavailable"})
}

// chatActor is an alias used only to keep the transport signature consistent
// without granting plugin administration any chat-domain authority.
type chatActor = chat.Actor
