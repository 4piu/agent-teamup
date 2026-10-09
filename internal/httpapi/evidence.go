package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/4piu/agent-teamup/internal/evidence"
)

// GrantAuthorizationScheme authenticates the evidence route, and only it.
const GrantAuthorizationScheme = "TeamupGrant"

var unauthenticatedGrant = apiError{Status: http.StatusUnauthorized, Code: "unauthenticated", Message: "report grant is not authenticated"}

func parseGrantAuthorization(header http.Header) (evidence.Secret, error) {
	var values []string
	for name, candidates := range header {
		if strings.EqualFold(name, "Authorization") {
			values = append(values, candidates...)
		}
	}
	prefix := GrantAuthorizationScheme + " "
	if len(values) != 1 || !strings.HasPrefix(values[0], prefix) {
		return evidence.Secret{}, evidence.ErrUnauthenticated
	}
	return evidence.ParseSecret(values[0][len(prefix):])
}

// postEvidence accepts evidence-only reports through a report grant. P0
// issues no grants and has no source handler, so an authenticated grant gets
// grant_admission_unavailable; P2 (invocations) and P3 (cleanup creators)
// add the handlers.
func (server *Server) postEvidence(writer http.ResponseWriter, request *http.Request) {
	if !server.requireReady(writer) {
		return
	}
	if request.URL.RawQuery != "" {
		writeError(writer, invalidRequest(errors.New("query parameters are not accepted by this route")))
		return
	}
	secret, err := parseGrantAuthorization(request.Header)
	if err != nil {
		writeError(writer, unauthenticatedGrant)
		return
	}
	if _, err := server.repository.AuthenticateReportGrant(request.Context(), secret); err != nil {
		if errors.Is(err, evidence.ErrUnauthenticated) {
			writeError(writer, unauthenticatedGrant)
			return
		}
		writeError(writer, mapError(err))
		return
	}
	var body map[string]json.RawMessage
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body == nil {
		writeError(writer, invalidRequest(errors.New("request body must be a JSON object")))
		return
	}
	writeError(writer, apiError{Status: http.StatusConflict, Code: "grant_admission_unavailable",
		Message: "no evidence handler accepts this grant's admission yet"})
}
