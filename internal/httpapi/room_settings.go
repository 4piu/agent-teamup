package httpapi

import (
	"net/http"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

type roomSettingsDocument struct {
	AllowDismissedRejoin bool   `json:"allow_dismissed_rejoin"`
	Revision             int64  `json:"revision"`
	UpdatedAt            string `json:"updated_at"`
}

func roomSettingsToDocument(settings chat.RoomSettings) roomSettingsDocument {
	return roomSettingsDocument{
		AllowDismissedRejoin: settings.AllowDismissedRejoin,
		Revision:             settings.Revision,
		UpdatedAt:            settings.UpdatedAt.UTC().Format(rfc3339Nano),
	}
}

func (server *Server) getRoomSettings(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	if err := requireEmptyBody(request); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	settings, err := server.repository.RoomSettings(request.Context(), actor)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, roomSettingsToDocument(settings))
}

func (server *Server) patchRoomSettings(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	var body struct {
		ExpectedRevision     int64 `json:"expected_revision"`
		AllowDismissedRejoin bool  `json:"allow_dismissed_rejoin"`
	}
	if err := decodeStrictRequired(request, &body, maxRequestBodyBytes, "expected_revision", "allow_dismissed_rejoin"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	settings, err := server.repository.UpdateRoomSettings(request.Context(), actor, body.ExpectedRevision, body.AllowDismissedRejoin)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, roomSettingsToDocument(settings))
}
