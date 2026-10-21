package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
)

type ServiceDirectory interface {
	Services(context.Context) ([]plugins.ServiceView, error)
	Service(context.Context, string) (plugins.ServiceView, error)
	PublishService(context.Context, session.Credential, string, plugins.ServicePublicationRequest) (plugins.ServicePublication, error)
}

type serviceChangePublisher interface {
	PublishServiceChanges(context.Context, session.Credential, string, plugins.ServiceChangesRequest) (plugins.ServiceChangesResult, error)
}

func (server *Server) publishServiceChanges(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	if !server.requireReady(writer) {
		return
	}
	if server.serviceDirectory == nil {
		writeServiceDirectoryUnavailable(writer)
		return
	}
	serviceID := request.PathValue("service_id")
	if identity.Validate(serviceID, "svc") != nil {
		writeError(writer, invalidRequest(errors.New("invalid service ID")))
		return
	}
	var body plugins.ServiceChangesRequest
	if err := decodeStrictLimit(request, &body, 64<<10); err != nil {
		writeError(writer, apiError{Status: http.StatusBadRequest, Code: "invalid_request", Message: err.Error()})
		return
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	publisher, ok := server.serviceDirectory.(serviceChangePublisher)
	if !ok {
		writeServiceDirectoryUnavailable(writer)
		return
	}
	result, err := publisher.PublishServiceChanges(request.Context(), credential, serviceID, body)
	if err != nil {
		var limited *plugins.ServiceChangeRateLimited
		if errors.As(err, &limited) {
			writer.Header().Set("Retry-After", strconv.Itoa(limited.RetryAfter))
		}
		writeError(writer, mapPluginError(err))
		return
	}
	writeJSON(writer, http.StatusOK, result)
}

type ServiceAuthentication interface {
	AuthenticateService(context.Context, session.Credential) (plugins.ServiceSession, error)
	AuthenticateServiceFinalizer(context.Context, session.Credential) (plugins.ServiceSession, error)
	LookupService(context.Context, session.Credential) (plugins.ServiceSession, error)
	ServiceContext(context.Context, session.Credential) (plugins.ServiceContext, error)
}

func (server *Server) getServiceContext(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	if !server.requireReady(writer) {
		return
	}
	if request.URL.RawQuery != "" {
		writeError(writer, invalidRequest(errors.New("query parameters are not accepted by this route")))
		return
	}
	if server.serviceAuthentication == nil {
		writeServiceDirectoryUnavailable(writer)
		return
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	serviceContext, err := server.serviceAuthentication.ServiceContext(request.Context(), credential)
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	writeJSON(writer, http.StatusOK, serviceContext)
}

func (server *Server) listServices(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	if server.serviceDirectory == nil {
		writeServiceDirectoryUnavailable(writer)
		return
	}
	services, err := server.serviceDirectory.Services(request.Context())
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"services": services})
}

func (server *Server) getService(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	if server.serviceDirectory == nil {
		writeServiceDirectoryUnavailable(writer)
		return
	}
	serviceID := request.PathValue("service_id")
	if prefix, found := strings.CutSuffix(serviceID, ":health-and-operations"); found && identity.Validate(prefix, "svc") == nil {
		methodNotAllowed(writer, request)
		return
	}
	if err := identity.Validate(serviceID, "svc"); err != nil {
		writeError(writer, invalidRequest(errors.New("invalid service ID")))
		return
	}
	service, err := server.serviceDirectory.Service(request.Context(), serviceID)
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"service": service})
}

func (server *Server) serviceAction(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	if !server.requireReady(writer) {
		return
	}
	if request.URL.RawQuery != "" {
		writeError(writer, invalidRequest(errors.New("query parameters are not accepted by this route")))
		return
	}
	value := request.PathValue("service_action")
	index := strings.LastIndexByte(value, ':')
	if index < 0 && identity.Validate(value, "svc") == nil {
		methodNotAllowed(writer, request)
		return
	}
	if index <= 0 || value[index+1:] != "health-and-operations" {
		writeError(writer, apiError{Status: http.StatusNotFound, Code: "not_found", Message: "resource was not found"})
		return
	}
	serviceID := value[:index]
	if err := identity.Validate(serviceID, "svc"); err != nil {
		writeError(writer, invalidRequest(errors.New("invalid service ID")))
		return
	}
	if server.serviceDirectory == nil {
		writeServiceDirectoryUnavailable(writer)
		return
	}
	var body plugins.ServicePublicationRequest
	if err := decodeStrictLimit(request, &body, maxAgentStatusBodyBytes); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	publication, err := server.serviceDirectory.PublishService(request.Context(), credential, serviceID, body)
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	setExpiryHeader(writer, publicationSession(publication))
	writeJSON(writer, http.StatusOK, map[string]any{"service": publication})
}

func publicationSession(publication plugins.ServicePublication) session.Session {
	return session.Session{ExpiresAt: publication.SessionExpiresAt}
}

func writeServiceDirectoryUnavailable(writer http.ResponseWriter) {
	writeError(writer, apiError{Status: http.StatusServiceUnavailable, Code: "plugin_unavailable", Message: "service directory is unavailable"})
}
