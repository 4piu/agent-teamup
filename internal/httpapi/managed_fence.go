package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/identity"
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

func (server *Server) getManagedDeliveryFence(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	memberID := request.PathValue("member_id")
	if identity.Validate(memberID, "mem") != nil {
		writeError(writer, invalidRequest(errors.New("invalid member ID")))
		return
	}
	actor, auth, ok := server.managedFenceActor(writer, request)
	if !ok {
		return
	}
	fence, err := server.repository.ManagedFenceStatus(request.Context(), actor, memberID)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	setExpiryHeader(writer, auth)
	writeJSON(writer, http.StatusOK, chat.ManagedFenceResult{Fence: fence})
}

func (server *Server) managedMemberAction(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	value := request.PathValue("member_action")
	memberID, action, found := strings.Cut(value, ":")
	if !found || (action != "fence-deliveries" && action != "release-deliveries" && action != "recover-deliveries") {
		writeError(writer, apiError{Status: http.StatusNotFound, Code: "not_found", Message: "resource was not found"})
		return
	}
	if identity.Validate(memberID, "mem") != nil {
		writeError(writer, invalidRequest(errors.New("invalid member ID")))
		return
	}
	actor, auth, ok := server.managedFenceActor(writer, request)
	if !ok {
		return
	}
	if action == "recover-deliveries" {
		var body struct {
			ExpectedRevision *int64 `json:"expected_revision"`
			OperationToken   string `json:"operation_token"`
			RecoveryToken    string `json:"recovery_token"`
		}
		if err := decodeStrictLimit(request, &body, maxAgentStatusBodyBytes); err != nil {
			writeError(writer, invalidRequest(err))
			return
		}
		if body.ExpectedRevision == nil {
			writeError(writer, invalidRequest(errors.New("expected_revision is required")))
			return
		}
		result, err := server.repository.ManagedRecoverFence(request.Context(), actor, memberID, chat.ManagedFenceRecoveryRequest{
			ExpectedRevision: *body.ExpectedRevision, OperationToken: body.OperationToken, RecoveryToken: body.RecoveryToken,
		})
		if err != nil {
			writeError(writer, mapError(err))
			return
		}
		setExpiryHeader(writer, auth)
		writeJSON(writer, http.StatusOK, result)
		return
	}
	var body struct {
		ExpectedRevision *int64 `json:"expected_revision"`
		OperationToken   string `json:"operation_token"`
	}
	if err := decodeStrictLimit(request, &body, maxAgentStatusBodyBytes); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body.ExpectedRevision == nil {
		writeError(writer, invalidRequest(errors.New("expected_revision is required")))
		return
	}
	fenceRequest := chat.ManagedFenceRequest{ExpectedRevision: *body.ExpectedRevision, OperationToken: body.OperationToken}
	var result chat.ManagedFenceResult
	var err error
	if action == "fence-deliveries" {
		result, err = server.repository.ManagedFence(request.Context(), actor, memberID, fenceRequest)
	} else {
		result, err = server.repository.ManagedRelease(request.Context(), actor, memberID, fenceRequest)
	}
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	setExpiryHeader(writer, auth)
	writeJSON(writer, http.StatusOK, result)
}
