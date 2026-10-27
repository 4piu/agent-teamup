package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/projectbackup"
	"github.com/4piu/agent-teamup/internal/session"
)

type backupRequest struct {
	Target string `json:"target"`
}

func (server *Server) createBackup(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chat.Actor) {
	if snapshot.Role != session.RoleOperator {
		writeError(writer, apiError{Status: http.StatusForbidden, Code: "forbidden", Message: "operation is not authorized"})
		return
	}
	var body backupRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	body.Target = strings.TrimSpace(body.Target)
	if body.Target == "" {
		writeError(writer, invalidRequest(errors.New("target is required")))
		return
	}
	result, err := server.repository.Backup(request.Context(), body.Target)
	if err != nil {
		if errors.Is(err, projectbackup.ErrAlreadyRunning) {
			writeError(writer, apiError{Status: http.StatusConflict, Code: "backup_in_progress", Message: err.Error()})
			return
		}
		writeError(writer, apiError{Status: http.StatusInternalServerError, Code: "backup_failed", Message: err.Error()})
		return
	}
	writeJSON(writer, http.StatusCreated, map[string]any{"path": result.Path, "missing": result.Missing})
}
