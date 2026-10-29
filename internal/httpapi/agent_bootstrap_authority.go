package httpapi

import (
	"errors"
	"net/http"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

func (server *Server) managedFenceActor(writer http.ResponseWriter, request *http.Request) (chat.ManagedServiceActor, session.Session, bool) {
	if !server.requireReady(writer) {
		return chat.ManagedServiceActor{}, session.Session{}, false
	}
	if request.URL.RawQuery != "" {
		writeError(writer, invalidRequest(errors.New("query parameters are not accepted by this route")))
		return chat.ManagedServiceActor{}, session.Session{}, false
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return chat.ManagedServiceActor{}, session.Session{}, false
	}
	room, roomErr := server.repository.Heartbeat(request.Context(), credential)
	if roomErr == nil {
		return chat.ManagedServiceActor{Actor: chat.ActorFromSession(room)}, room, true
	}
	if !isRoomAuthenticationError(roomErr) || server.serviceAuthentication == nil {
		writeError(writer, mapError(roomErr))
		return chat.ManagedServiceActor{}, session.Session{}, false
	}
	authenticated, err := server.serviceAuthentication.AuthenticateService(request.Context(), credential)
	if err != nil {
		writeError(writer, mapPluginError(err))
		return chat.ManagedServiceActor{}, session.Session{}, false
	}
	// These routes are the session-manager's protocol; another plugin's
	// service has no state they could act on.
	if authenticated.PluginID != "teamup.session-manager" {
		writeError(writer, apiError{Status: http.StatusForbidden, Code: "forbidden", Message: "operation is not authorized"})
		return chat.ManagedServiceActor{}, session.Session{}, false
	}
	return chat.ManagedServiceActor{
		SessionID: authenticated.Session.ID, ServerInstanceID: authenticated.Session.ServerInstanceID,
		ServiceID: authenticated.ServiceID, PluginID: authenticated.PluginID,
		EnablementRevision: authenticated.EnablementRevision,
	}, authenticated.Session, true
}
