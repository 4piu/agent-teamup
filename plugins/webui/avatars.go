package webui

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
)

// Member pictures chosen in the Web UI (owner, 2026-10-13: "avatar settings
// saved as webui config at project level", edited in "Edit details"). The
// browser draws each picture from a seed; a member without an entry uses its
// member ID. The choices live in this plugin's own project config directory,
// so every browser and every launch for the project shows the same pictures.
// Nothing outside the Web UI reads them.
const avatarsFile = "avatars.json"

type avatarChoice struct {
	Seed string `json:"seed"`
}

type avatarsDocument struct {
	Revision int64                   `json:"revision"`
	Members  map[string]avatarChoice `json:"members"`
}

// avatarUpdate replaces one member's picture when it is still the one the
// editor started from (expected_seed; null for the default picture), so
// choices for other members never conflict with it.
type avatarUpdate struct {
	MemberID     string          `json:"member_id"`
	ExpectedSeed json.RawMessage `json:"expected_seed"`
	Seed         *string         `json:"seed"`
}

// optionalSeed reads a present JSON string or null.
func optionalSeed(raw json.RawMessage) (*string, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var value *string
	if json.Unmarshal(raw, &value) != nil || (value != nil && !avatarSeed.MatchString(*value)) {
		return nil, false
	}
	return value, true
}

var (
	avatarMemberID = regexp.MustCompile(`^[A-Za-z0-9_]{1,128}$`)
	avatarSeed     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

func (launcher *launcher) avatarsPath() string {
	return filepath.Join(*launcher.bootstrap.ConfigPath, avatarsFile)
}

func readAvatars(path string) (avatarsDocument, error) {
	document := avatarsDocument{Members: map[string]avatarChoice{}}
	err := readConfigDocument(path, "picture list", &document, func() bool { return document.Revision >= 0 })
	if document.Members == nil {
		document.Members = map[string]avatarChoice{}
	}
	return document, err
}

func (launcher *launcher) serveAvatars(writer http.ResponseWriter, request *http.Request) {
	if !launcher.authenticatedBrowser(request) {
		http.Error(writer, "browser session unavailable", http.StatusUnauthorized)
		return
	}
	if request.Method == http.MethodGet {
		document, err := readAvatars(launcher.avatarsPath())
		if err != nil {
			writeConfigError(writer, http.StatusInternalServerError, "avatars_unreadable", err.Error(), nil)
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
		writeConfigError(writer, http.StatusUnsupportedMediaType, "invalid_request", "Send the picture choice as JSON.", nil)
		return
	}
	var update avatarUpdate
	decoder := json.NewDecoder(http.MaxBytesReader(writer, request.Body, maximumBrowserBodyBytes))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&update)
	expected, expectedValid := optionalSeed(update.ExpectedSeed)
	if err != nil || requireJSONEOF(decoder) != nil || !expectedValid ||
		!avatarMemberID.MatchString(update.MemberID) || (update.Seed != nil && !avatarSeed.MatchString(*update.Seed)) {
		writeConfigError(writer, http.StatusBadRequest, "invalid_request", "The picture choice is not valid.", nil)
		return
	}
	document, status, err := launcher.updateAvatars(update.MemberID, expected, update.Seed)
	if err != nil {
		code := "avatars_unwritable"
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

// updateAvatars applies one choice when the member's picture is still the
// expected one; the revision then advances so readers can order lists.
// Saves are serialized in this process and, through a lock on the config
// directory, with any other Web UI launched for the same project.
func (launcher *launcher) updateAvatars(memberID string, expected, seed *string) (*avatarsDocument, int, error) {
	unlock, err := launcher.lockConfig()
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	defer unlock()
	path := launcher.avatarsPath()
	document, err := readAvatars(path)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	current, chosen := document.Members[memberID]
	if chosen != (expected != nil) || (chosen && current.Seed != *expected) {
		return &document, http.StatusConflict, errors.New("This picture was changed elsewhere. Review the current picture and choose again.")
	}
	if seed == nil {
		delete(document.Members, memberID)
	} else {
		document.Members[memberID] = avatarChoice{Seed: *seed}
	}
	document.Revision++
	if err := writeConfigDocument(path, document); err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("cannot save %s: %w", path, err)
	}
	return &document, http.StatusOK, nil
}
