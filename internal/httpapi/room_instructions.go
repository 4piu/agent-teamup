package httpapi

import (
	"errors"
	"net/http"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

// Six bytes per UTF-8 byte allows even fully escaped control/HTML text.
// The 51-byte fixed request includes the largest accepted revision; the
// remaining 1024 bytes allow JSON layout without a smaller generic guard.
const maxRoomInstructionBodyBytes = 6*chat.MaxRoomInstructionBytes + 51 + 1024

type roomInstructionsDocument struct {
	RoomID         string  `json:"room_id"`
	Text           string  `json:"text"`
	Revision       int64   `json:"revision"`
	AuthorRole     *string `json:"author_role"`
	AuthorMemberID *string `json:"author_member_id"`
	UpdatedAt      *string `json:"updated_at"`
}

func roomInstructionsToDocument(value chat.RoomInstructions) roomInstructionsDocument {
	result := roomInstructionsDocument{RoomID: value.RoomID, Text: value.Text, Revision: value.Revision}
	if value.Revision != 0 {
		result.AuthorRole = &value.AuthorRole
		if value.AuthorMemberID != "" {
			result.AuthorMemberID = &value.AuthorMemberID
		}
		updated := formatTime(value.UpdatedAt)
		result.UpdatedAt = &updated
	}
	return result
}

func (server *Server) getRoomInstructions(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	if err := requireEmptyBody(request); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	value, err := server.repository.RoomInstructions(request.Context())
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, roomInstructionsToDocument(value))
}

func (server *Server) putRoomInstructions(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	var body struct {
		ExpectedRevision *int64  `json:"expected_revision"`
		Text             *string `json:"text"`
	}
	if err := decodeStrictRequired(request, &body, maxRoomInstructionBodyBytes, "expected_revision", "text"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body.ExpectedRevision == nil || body.Text == nil {
		writeError(writer, invalidRequest(errors.New("revision and text must not be null")))
		return
	}
	value, err := server.repository.UpdateRoomInstructions(request.Context(), actor, *body.ExpectedRevision, *body.Text)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, roomInstructionsToDocument(value))
}
