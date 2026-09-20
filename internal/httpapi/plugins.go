package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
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
	ExpectedRevision    *int64                `json:"expected_revision"`
	StartupMode         *string               `json:"startup_mode"`
	ConfigPath          json.RawMessage       `json:"config_path"`
	ApprovedPermissions *[]plugins.Permission `json:"approved_permissions"`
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
	if body.ExpectedRevision == nil || *body.ExpectedRevision < 0 || body.StartupMode == nil || body.ConfigPath == nil || body.ApprovedPermissions == nil {
		writeError(writer, invalidRequest(errors.New("expected_revision, startup_mode, config_path, and approved_permissions are required")))
		return
	}
	if *body.StartupMode != string(plugins.StartupManual) && *body.StartupMode != string(plugins.StartupWithProject) {
		writeError(writer, invalidRequest(errors.New("startup_mode must be manual or with_project")))
		return
	}
	configPath, err := decodeNullableConfigPath(body.ConfigPath)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if server.pluginAdministration == nil {
		writePluginAdministrationUnavailable(writer)
		return
	}
	result, err := server.pluginAdministration.Enable(request.Context(), snapshot, pluginID, plugins.EnableRequest{
		ExpectedRevision:    *body.ExpectedRevision,
		StartupMode:         plugins.StartupMode(*body.StartupMode),
		ConfigPath:          configPath,
		ApprovedPermissions: *body.ApprovedPermissions,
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
	writeJSON(writer, http.StatusOK, map[string]any{"changed": result.Changed, "plugin": status})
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

func decodeNullableConfigPath(raw json.RawMessage) (string, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || value == "" {
		return "", errors.New("config_path must be null or a non-empty string")
	}
	return value, nil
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
