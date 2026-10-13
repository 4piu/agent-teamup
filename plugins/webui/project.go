package webui

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The Web UI's project alias is presentation metadata shared by browsers,
// not a change to the core project identity or the CLI's project name.
const projectFile = "project.json"

type projectDocument struct {
	Revision int64   `json:"revision"`
	Alias    *string `json:"alias"`
}

type projectUpdate struct {
	ExpectedAlias json.RawMessage `json:"expected_alias"`
	Alias         json.RawMessage `json:"alias"`
}

// Require an explicit string or null, so an omitted alias cannot clear it.
func optionalAlias(raw json.RawMessage) (*string, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var alias *string
	if json.Unmarshal(raw, &alias) != nil {
		return nil, false
	}
	return alias, true
}

// Decision: count Unicode code points, not encoded bytes, and trim only the
// new alias. Serves: the requested 1–128-character Unicode project label and
// exact comparison with the value the editor saw. Alternative: byte limits
// would shorten non-ASCII names; cost: character-count validation on writes.
func normalizedAlias(alias *string) (*string, bool) {
	if alias == nil {
		return nil, true
	}
	value := strings.TrimSpace(*alias)
	if length := utf8.RuneCountInString(value); length == 0 || length > 128 {
		return nil, false
	}
	if strings.ContainsFunc(value, unicode.IsControl) {
		return nil, false
	}
	return &value, true
}

func (launcher *launcher) projectPath() string {
	return filepath.Join(*launcher.bootstrap.ConfigPath, projectFile)
}

func readProject(path string) (projectDocument, error) {
	var document projectDocument
	err := readConfigDocument(path, "project name", &document, func() bool {
		normal, valid := normalizedAlias(document.Alias)
		return document.Revision >= 0 && valid && equalAlias(normal, document.Alias)
	})
	return document, err
}

func equalAlias(left, right *string) bool {
	return (left == nil && right == nil) || (left != nil && right != nil && *left == *right)
}

func (launcher *launcher) serveProject(writer http.ResponseWriter, request *http.Request) {
	if !launcher.authenticatedBrowser(request) {
		http.Error(writer, "browser session unavailable", http.StatusUnauthorized)
		return
	}
	if request.Method == http.MethodGet {
		document, err := readProject(launcher.projectPath())
		if err != nil {
			writeConfigError(writer, http.StatusInternalServerError, "project_unreadable", err.Error(), nil)
			return
		}
		writeBrowserJSON(writer, document)
		return
	}
	if !sameOrigin(request, false) || !sameToken(request.Header.Get("X-Teamup-CSRF"), launcher.csrfToken) {
		http.Error(writer, "invalid mutation origin or CSRF token", http.StatusForbidden)
		return
	}
	if !isJSON(request.Header.Get("Content-Type")) {
		writeConfigError(writer, http.StatusUnsupportedMediaType, "invalid_request", "Send the project name as JSON.", nil)
		return
	}
	var update projectUpdate
	decoder := json.NewDecoder(http.MaxBytesReader(writer, request.Body, maximumBrowserBodyBytes))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&update)
	expected, expectedValid := optionalAlias(update.ExpectedAlias)
	alias, aliasValid := optionalAlias(update.Alias)
	alias, normalized := normalizedAlias(alias)
	if err != nil || requireJSONEOF(decoder) != nil || !expectedValid || !aliasValid || !normalized {
		writeConfigError(writer, http.StatusBadRequest, "invalid_request", "The project name must contain 1–128 characters and no control characters, or null to clear it.", nil)
		return
	}
	document, status, err := launcher.updateProject(expected, alias)
	if err != nil {
		code := "project_unwritable"
		if status == http.StatusConflict {
			code = "revision_conflict"
		}
		var current any
		if document != nil {
			current = document
		}
		writeConfigError(writer, status, code, err.Error(), current)
		return
	}
	writeBrowserJSON(writer, document)
}

func (launcher *launcher) updateProject(expected, alias *string) (*projectDocument, int, error) {
	unlock, err := launcher.lockConfig()
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	defer unlock()
	path := launcher.projectPath()
	document, err := readProject(path)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if !equalAlias(document.Alias, expected) {
		return &document, http.StatusConflict, errors.New("The project name was changed elsewhere. Review it and save again.")
	}
	document.Alias = alias
	document.Revision++
	if err := writeConfigDocument(path, document); err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("cannot save %s: %w", path, err)
	}
	return &document, http.StatusOK, nil
}
