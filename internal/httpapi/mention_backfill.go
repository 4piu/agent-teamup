package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

// mentionBackfillRequest is one dry-run page or one apply.
type mentionBackfillRequest struct {
	Mode            string          `json:"mode"`
	Mapping         json.RawMessage `json:"mapping"`
	ThroughSequence *int64          `json:"through_sequence,omitempty"`
	ExpectedDigest  *string         `json:"expected_digest,omitempty"`
	Cursor          *string         `json:"cursor,omitempty"`
	Limit           *int            `json:"limit,omitempty"`
}

// mentionBackfill is the operator-only backfill of old @Token text. A dry
// run is read-only and paged; an apply writes the approved candidates.
func (server *Server) mentionBackfill(writer http.ResponseWriter, request *http.Request, caller session.Session, actor chat.Actor) {
	if caller.Role != session.RoleOperator {
		writeError(writer, mapError(chat.ErrForbidden))
		return
	}
	var body mentionBackfillRequest
	if err := decodeStrictLimit(request, &body, maxRequestBodyBytes); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	mapping, err := chat.ParseBackfillMapping(body.Mapping)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	parsed := chat.BackfillRequest{Mode: body.Mode, Mapping: mapping, ThroughSequence: body.ThroughSequence}
	if body.ExpectedDigest != nil {
		parsed.ExpectedDigest = *body.ExpectedDigest
	}
	switch body.Mode {
	case "dry_run":
		if body.Cursor != nil {
			parsed.Cursor = *body.Cursor
		}
		if body.Limit != nil {
			parsed.Limit = *body.Limit
		}
		preview, err := server.repository.PreviewMentionBackfill(request.Context(), actor, parsed)
		if err != nil {
			writeError(writer, mapError(err))
			return
		}
		writeJSON(writer, http.StatusOK, preview)
	case "apply":
		if body.Cursor != nil || body.Limit != nil {
			writeError(writer, invalidRequest(errors.New("apply takes no cursor or limit")))
			return
		}
		if parsed.IdempotencyKey, err = idempotencyKey(request.Header); err != nil {
			writeError(writer, invalidRequest(err))
			return
		}
		result, err := server.repository.ApplyMentionBackfill(request.Context(), actor, parsed)
		if err != nil {
			writeError(writer, mapError(err))
			return
		}
		writeJSON(writer, http.StatusOK, result)
	default:
		writeError(writer, invalidRequest(errors.New("mode must be dry_run or apply")))
	}
}
