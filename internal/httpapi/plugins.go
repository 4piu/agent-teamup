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
	statuses, err := server.pluginStatuses(request.Context())
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"plugins": statuses})
}

func (server *Server) pluginStatuses(ctx context.Context) ([]plugins.PluginStatus, error) {
	if server.pluginAdministration == nil {
		return nil, nil
	}
	statuses, err := server.pluginAdministration.Statuses(ctx)
	if err != nil || server.pluginPackages == nil {
		return statuses, err
	}
	// Disabled enablement tombstones preserve identity, but aren't installed plugins.
	installed := make([]plugins.PluginStatus, 0, len(statuses))
	for _, status := range statuses {
		_, err := server.pluginPackages.registry.Get(ctx, status.PluginID)
		if !status.Enabled && errors.Is(err, plugins.ErrRegistrationNotFound) {
			continue
		}
		if err != nil && !errors.Is(err, plugins.ErrRegistrationNotFound) {
			return nil, err
		}
		installed = append(installed, status)
	}
	return installed, nil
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
	ExpectedRevision *int64 `json:"expected_revision"`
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
	if body.ExpectedRevision == nil || *body.ExpectedRevision < 0 {
		writeError(writer, invalidRequest(errors.New("expected_revision is required and must be non-negative")))
		return
	}
	if server.pluginAdministration == nil {
		writePluginAdministrationUnavailable(writer)
		return
	}
	if server.pluginPackages != nil {
		finish, failure := server.pluginPackages.beginControl(pluginID)
		if failure != nil {
			writeError(writer, *failure)
			return
		}
		defer finish()
	}
	result, err := server.pluginAdministration.Enable(request.Context(), snapshot, pluginID, plugins.EnableRequest{
		ExpectedRevision: *body.ExpectedRevision,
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
	pluginID := value[:index]
	if err := plugins.ValidatePluginID(pluginID); err != nil {
		writeError(writer, invalidRequest(errors.New("invalid plugin ID")))
		return
	}
	action := value[index+1:]
	if action == "remove" {
		server.removePlugin(writer, request, snapshot, pluginID)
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
	if server.pluginPackages != nil {
		finish, failure := server.pluginPackages.beginControl(pluginID)
		if failure != nil {
			writeError(writer, *failure)
			return
		}
		defer finish()
	}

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
