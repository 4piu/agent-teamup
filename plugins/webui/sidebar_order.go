package webui

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
)

// The owner's order for the channel list and the member list (AT-29). One
// document holds both lists and is replaced whole under a revision, next to the
// picture document, so every browser shows the same order. Nothing outside the
// Web UI reads it: agents never see it, and it has no effect on messaging,
// membership or routing. The effective order is derived in the browser (saved
// first, new at the end, deleted skipped), so this file only stores the lists.
const (
	sidebarOrderFile = "sidebar-order.json"
	// The document is at most this many bytes as stored, enforced on read and on PUT.
	maximumSidebarOrderBytes = 256 << 10
)

var sidebarOrderID = regexp.MustCompile(`^[A-Za-z0-9_]{1,128}$`)

type sidebarOrderDocument struct {
	Revision int64    `json:"revision"`
	Channels []string `json:"channels"`
	Members  []string `json:"members"`
}

// sidebarOrderUpdate replaces both lists when expected_revision is current.
// Unknown IDs are accepted: a list may be ahead of or behind the roster.
type sidebarOrderUpdate struct {
	ExpectedRevision *int64   `json:"expected_revision"`
	Channels         []string `json:"channels"`
	Members          []string `json:"members"`
}

func (launcher *launcher) sidebarOrderPath() string {
	return filepath.Join(*launcher.bootstrap.ConfigPath, sidebarOrderFile)
}

// validSidebarList accepts a present list of unique, well-formed IDs.
func validSidebarList(list []string) bool {
	if list == nil {
		return false
	}
	seen := make(map[string]bool, len(list))
	for _, id := range list {
		if !sidebarOrderID.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func (document sidebarOrderDocument) valid() bool {
	return document.Revision >= 0 && validSidebarList(document.Channels) && validSidebarList(document.Members)
}

// readSidebarOrder returns the saved document, or the exact default when there
// is no file. An oversized or malformed file is reported and never reset.
func readSidebarOrder(path string) (sidebarOrderDocument, error) {
	document := sidebarOrderDocument{Channels: []string{}, Members: []string{}}
	if info, err := os.Stat(path); err == nil && info.Size() > maximumSidebarOrderBytes {
		return document, fmt.Errorf("%s is larger than the %d KiB limit for the order list; fix or remove it", path, maximumSidebarOrderBytes>>10)
	}
	err := readConfigDocument(path, "order list", &document, func() bool { return document.valid() })
	if document.Channels == nil {
		document.Channels = []string{}
	}
	if document.Members == nil {
		document.Members = []string{}
	}
	return document, err
}

func (launcher *launcher) serveSidebarOrder(writer http.ResponseWriter, request *http.Request) {
	grant, ok := launcher.authorizeBrowser(writer, request, request.Method != http.MethodGet, true)
	if !ok {
		return
	}
	defer grant.done()
	if request.Method == http.MethodGet {
		document, err := readSidebarOrder(launcher.sidebarOrderPath())
		if err != nil {
			writeConfigError(writer, http.StatusInternalServerError, "sidebar_order_unreadable", err.Error(), nil)
			return
		}
		writeBrowserJSON(writer, document)
		return
	}
	if !isJSON(request.Header.Get("Content-Type")) {
		writeConfigError(writer, http.StatusUnsupportedMediaType, "invalid_request", "Send the order as JSON.", nil)
		return
	}
	var update sidebarOrderUpdate
	decoder := json.NewDecoder(http.MaxBytesReader(writer, request.Body, maximumSidebarOrderBytes))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&update)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeConfigErrorDetails(writer, http.StatusRequestEntityTooLarge, "order_too_large", sidebarOrderTooLarge(), nil, sidebarOrderLimit())
		return
	}
	if err != nil || requireJSONEOF(decoder) != nil || update.ExpectedRevision == nil || *update.ExpectedRevision < 0 ||
		!validSidebarList(update.Channels) || !validSidebarList(update.Members) {
		writeConfigError(writer, http.StatusBadRequest, "invalid_request", "The order is not valid: each list needs unique, well-formed IDs.", nil)
		return
	}
	document, status, code, err := launcher.updateSidebarOrder(*update.ExpectedRevision, update.Channels, update.Members)
	if err != nil {
		var current any
		if document != nil {
			current = document
		}
		var details map[string]any
		if status == http.StatusRequestEntityTooLarge {
			details = sidebarOrderLimit()
		}
		writeConfigErrorDetails(writer, status, code, err.Error(), current, details)
		return
	}
	writeBrowserJSON(writer, document)
}

// sidebarOrderLimit is the limit a too-large order exceeded, in bytes, for the page to name.
func sidebarOrderLimit() map[string]any {
	return map[string]any{"limit_bytes": maximumSidebarOrderBytes}
}

func sidebarOrderTooLarge() string {
	return fmt.Sprintf("The order list is larger than the %d KiB limit; the saved order is unchanged.", maximumSidebarOrderBytes>>10)
}

// updateSidebarOrder replaces both lists when the revision is still the one the
// caller saw; the revision then advances. Saves are serialized in this process
// and, through the config directory lock, with any other Web UI for the project.
func (launcher *launcher) updateSidebarOrder(expected int64, channels, members []string) (*sidebarOrderDocument, int, string, error) {
	unlock, err := launcher.lockConfig()
	if err != nil {
		return nil, http.StatusInternalServerError, "sidebar_order_unwritable", err
	}
	defer unlock()
	path := launcher.sidebarOrderPath()
	document, err := readSidebarOrder(path)
	if err != nil {
		return nil, http.StatusInternalServerError, "sidebar_order_unreadable", err
	}
	if document.Revision != expected {
		return &document, http.StatusConflict, "revision_conflict", errors.New("The order was changed elsewhere. The current order is shown; repeat your move.")
	}
	next := sidebarOrderDocument{Revision: document.Revision + 1, Channels: channels, Members: members}
	// The stored document, with its indentation, must stay within the bound it is read against.
	if data, err := json.MarshalIndent(next, "", "  "); err != nil {
		return nil, http.StatusInternalServerError, "sidebar_order_unwritable", err
	} else if len(data)+1 > maximumSidebarOrderBytes {
		return nil, http.StatusRequestEntityTooLarge, "order_too_large", errors.New(sidebarOrderTooLarge())
	}
	if err := writeConfigDocument(path, next); err != nil {
		return nil, http.StatusInternalServerError, "sidebar_order_unwritable", fmt.Errorf("cannot save %s: %w", path, err)
	}
	return &next, http.StatusOK, "", nil
}
