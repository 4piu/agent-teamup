package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/session"
)

// ConfigService is the running room's configuration provider as the routes
// see it.
type ConfigService interface {
	// Document answers for its caller: memberID is the agent session's member,
	// whose effective values and revision it returns; empty is the folder view
	// (operator and service sessions).
	Document(ctx context.Context, memberID string) ConfigDocument
	Reload(context.Context) configprovider.Result
	Write(ctx context.Context, section, expectedRevision string, values map[string]json.RawMessage) (configprovider.Change, []configprovider.Problem, error)
}

// ConfigEntry is one setting: what is saved, what is running, and what the
// default is.
type ConfigEntry struct {
	Key       string `json:"key"`
	Saved     any    `json:"saved"`
	Running   any    `json:"running"`
	Default   any    `json:"default"`
	StartOnly bool   `json:"start_only"`
	Pending   bool   `json:"applies_at_next_start"`
	Meaning   string `json:"meaning"`
	// Display fields: the friendly name, the group, the unit and the room's
	// own range; null where a setting has none.
	Label      string `json:"label"`
	Group      string `json:"group"`
	Unit       string `json:"unit"`
	Minimum    *int64 `json:"minimum"`
	Maximum    *int64 `json:"maximum"`
	NeverValue *int64 `json:"never_value"`
	// ShownWith is the key of a boolean entry whose true value makes this
	// entry matter, or null. Display only.
	ShownWith *string `json:"shown_with"`
}

// ShownWith is the document value of an entry's shown-with key: null for none.
func ShownWith(key string) *string {
	if key == "" {
		return nil
	}
	return &key
}

// ConfigDocument is the answer to GET /v1/config.
type ConfigDocument struct {
	FilesEdited    *bool                                            `json:"files_edited,omitempty"`
	Problems       []string                                         `json:"problems"`
	Revision       string                                           `json:"revision"`
	Entries        []ConfigEntry                                    `json:"entries"`
	Templates      json.RawMessage                                  `json:"templates"`
	Plugins        map[string]json.RawMessage                       `json:"plugins"`
	PluginSettings *map[string]configprovider.PluginSettingsSection `json:"plugin_settings,omitempty"`
	// Members lists each member's override file (key to value). The folder view
	// only: an agent reads its own values in entries.
	Members map[string]map[string]int64 `json:"members,omitempty"`
}

// ConfigReloadResult is the answer to POST /v1/config:reload.
type ConfigReloadResult struct {
	// Outcome is "applied", "unchanged" or "refused".
	Outcome  string   `json:"outcome"`
	Revision string   `json:"revision"`
	Lines    []string `json:"lines"`
	Problems []string `json:"problems"`
}

// ConfigWriteResult is the answer to PUT /v1/config/{section}.
type ConfigWriteResult struct {
	Revision string   `json:"revision"`
	Lines    []string `json:"lines"`
}

type configWriteBody struct {
	ExpectedRevision string                     `json:"expected_revision"`
	Values           map[string]json.RawMessage `json:"values"`
}

func problemLines(problems []configprovider.Problem) []string {
	lines := make([]string, len(problems))
	for i, p := range problems {
		lines[i] = p.String()
	}
	return lines
}

func (server *Server) configUnavailable(w http.ResponseWriter) bool {
	if server.config == nil {
		writeError(w, apiError{Status: http.StatusServiceUnavailable, Code: "config_unavailable", Message: "the configuration is unavailable"})
		return true
	}
	return false
}

func (server *Server) getConfig(w http.ResponseWriter, r *http.Request, caller session.Session, _ chat.Actor) {
	if err := requireEmptyBody(r); err != nil {
		writeError(w, invalidRequest(err))
		return
	}
	if server.configUnavailable(w) {
		return
	}
	memberID := ""
	if caller.Role == session.RoleAgent {
		memberID = caller.ActingMemberID
	}
	document := server.config.Document(r.Context(), memberID)
	document.Problems = nonNilStrings(document.Problems)
	writeJSON(w, http.StatusOK, document)
}

func (server *Server) reloadConfig(w http.ResponseWriter, r *http.Request, caller session.Session, _ chat.Actor) {
	if !requirePluginOperator(w, caller) {
		return
	}
	if err := requireEmptyBody(r); err != nil {
		writeError(w, invalidRequest(err))
		return
	}
	if server.configUnavailable(w) {
		return
	}
	result := server.config.Reload(r.Context())
	document := ConfigReloadResult{Revision: result.Revision, Lines: []string{}, Problems: []string{}}
	switch {
	case len(result.Problems) > 0:
		document.Outcome, document.Problems = "refused", problemLines(result.Problems)
	case result.Applied:
		document.Outcome, document.Revision, document.Lines = "applied", result.Change.Revision, result.Change.Lines
	default:
		document.Outcome = "unchanged"
		document.Lines = append(document.Lines, result.Change.Lines...)
	}
	writeJSON(w, http.StatusOK, document)
}

func (server *Server) putConfigSection(w http.ResponseWriter, r *http.Request, caller session.Session, _ chat.Actor) {
	if !requirePluginOperator(w, caller) {
		return
	}
	var body configWriteBody
	if err := decodeStrictRequired(r, &body, maxRequestBodyBytes, "expected_revision", "values"); err != nil {
		writeError(w, invalidRequest(err))
		return
	}
	if server.configUnavailable(w) {
		return
	}
	section := r.PathValue("section")
	if section == "plugins" {
		// A plugin section is plugins/<id>; the id is the next path segment.
		section = "plugins/" + r.PathValue("plugin_id")
	}
	change, problems, err := server.config.Write(r.Context(), section, body.ExpectedRevision, body.Values)
	switch {
	case errors.Is(err, configprovider.ErrEdited):
		writeError(w, apiError{Status: http.StatusConflict, Code: "config_edited", Message: err.Error()})
	case errors.Is(err, configprovider.ErrStale):
		writeError(w, apiError{Status: http.StatusConflict, Code: "config_stale", Message: err.Error()})
	case len(problems) > 0:
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": map[string]any{"code": "config_invalid", "message": "Nothing written."}, "problems": problemLines(problems)})
	case err != nil:
		writeError(w, apiError{Status: http.StatusBadRequest, Code: "invalid_request", Message: err.Error()})
	default:
		writeJSON(w, http.StatusOK, ConfigWriteResult{Revision: change.Revision, Lines: change.Lines})
	}
}
