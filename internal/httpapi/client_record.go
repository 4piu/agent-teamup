package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

func (server *Server) requireSelfAgent(writer http.ResponseWriter, request *http.Request, snapshot session.Session) (string, bool) {
	memberID := request.PathValue("member_id")
	if memberID == "" || snapshot.ActingMemberID != memberID {
		writeError(writer, mapError(chat.ErrNotFound))
		return "", false
	}
	member, err := server.repository.GetMember(request.Context(), memberID)
	if err != nil {
		writeError(writer, mapError(err))
		return "", false
	}
	if member.Kind != chat.MemberAgent || member.Membership != chat.MemberActive {
		writeError(writer, mapError(chat.ErrNotFound))
		return "", false
	}
	return memberID, true
}

func (server *Server) getClientRecord(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chat.Actor) {
	memberID, ok := server.requireSelfAgent(writer, request, snapshot)
	if !ok {
		return
	}
	record, err := server.repository.GetClientRecord(request.Context(), memberID)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writer.Header().Set("Teamup-Revision", strconv.FormatInt(record.Revision, 10))
	if record.Revision == 0 {
		writer.WriteHeader(http.StatusNoContent)
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(record.Body)
}

func (server *Server) putClientRecord(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chat.Actor) {
	memberID, ok := server.requireSelfAgent(writer, request, snapshot)
	if !ok {
		return
	}
	values := request.Header.Values("Teamup-Revision")
	var revision int64
	var err error
	if len(values) == 1 {
		revision, err = strconv.ParseInt(values[0], 10, 64)
	}
	if len(values) != 1 || err != nil || revision < 0 || revision == math.MaxInt64 || strconv.FormatInt(revision, 10) != values[0] {
		writeError(writer, invalidRequest(errors.New("Teamup-Revision must be one nonnegative integer")))
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, chat.MaxClientRecordBytes+1))
	var tooLarge *http.MaxBytesError
	if len(body) > chat.MaxClientRecordBytes || errors.As(err, &tooLarge) {
		writeError(writer, mapError(chat.ErrClientRecordTooLarge))
		return
	}
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if !json.Valid(body) {
		writeError(writer, invalidRequest(errors.New("record must be valid JSON")))
		return
	}
	record, err := server.repository.CompareAndSetClientRecord(request.Context(), memberID, revision, body)
	if err == nil || errors.Is(err, chat.ErrStaleRevision) {
		writer.Header().Set("Teamup-Revision", strconv.FormatInt(record.Revision, 10))
	}
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}
