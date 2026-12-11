// Package webserver holds the local status contract between the Web UI and CLI.
package webserver

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

const StatusFile = "server.json"
const lockFile = "webui-server.lock"
const statusLockFile = "webui-status.lock"
const maxStatusSize = 4096

type Document struct {
	FormatVersion int       `json:"format_version"`
	PID           int       `json:"pid"`
	Listen        string    `json:"listen"`
	Address       string    `json:"address"`
	StartedAt     time.Time `json:"started_at"`
	Pairing       Pairing   `json:"pairing"`
}

type Pairing struct {
	State string    `json:"state"`
	Code  string    `json:"code,omitempty"`
	Until time.Time `json:"until"`
}

func DataDirectory(root string) string {
	return filepath.Join(root, ".teamup", "data", "plugins", "teamup.webui")
}

// AcquireStatusLock makes the current server eligible to publish status. The
// server takes this lock after clearing stale status, and releases it before
// releasing the server lock.
func AcquireStatusLock(ctx context.Context, directory string) (*localruntime.LifecycleLock, error) {
	return localruntime.AcquireLifecycleLock(ctx, filepath.Join(directory, statusLockFile))
}

// Inspect returns a held server lock and, if its owner has reached status
// publication, the server's document.
func Inspect(root, projectID string) (held bool, status *Document, err error) {
	directory := DataDirectory(root)
	lockDirectory, err := serverLockDirectory(root, projectID)
	if err != nil {
		return false, nil, err
	}
	held, err = exclusivelyHeld(filepath.Join(lockDirectory, lockFile))
	if err != nil || !held {
		return held, nil, err
	}
	publishing, err := exclusivelyHeld(filepath.Join(directory, statusLockFile))
	if err != nil || !publishing {
		return true, nil, err
	}
	return true, readDocument(filepath.Join(directory, StatusFile)), nil
}

func exclusivelyHeld(path string) (bool, error) {
	file, err := openStatus(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer file.Close()
	// Shared checks can run concurrently without looking like the server.
	err = trySharedLock(file)
	if lockContention(err) {
		return true, nil
	}
	return false, err
}

func readDocument(path string) *Document {
	file, err := openStatus(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	var document Document
	if valid, err := decodeDocument(file, &document); err != nil || !valid || !document.valid() {
		return nil
	}
	return &document
}

// UnmarshalJSON checks exact names before decoding the values. The default
// decoder would also accept differently cased names and an empty code in
// a state that does not have one.
func (document *Document) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if !hasFields(fields, "format_version", "pid", "listen", "address", "started_at", "pairing") {
		return errors.New("invalid Web UI status fields")
	}
	var pairing map[string]json.RawMessage
	if err := json.Unmarshal(fields["pairing"], &pairing); err != nil {
		return err
	}
	var state string
	if err := json.Unmarshal(pairing["state"], &state); err != nil {
		return err
	}
	validFields := hasFields(pairing, "state", "until")
	if state == "code" {
		validFields = hasFields(pairing, "state", "code", "until")
	}
	if !validFields {
		return errors.New("invalid Web UI pairing fields")
	}
	type wireDocument Document
	return json.Unmarshal(data, (*wireDocument)(document))
}

func hasFields(fields map[string]json.RawMessage, names ...string) bool {
	if len(fields) != len(names) {
		return false
	}
	for _, name := range names {
		if _, ok := fields[name]; !ok {
			return false
		}
	}
	return true
}

func (document Document) valid() bool {
	address, err := url.Parse(document.Address)
	if err != nil || address.Hostname() == "" || address.User != nil ||
		address.RawQuery != "" || address.Fragment != "" || (address.Scheme != "http" && address.Scheme != "https") {
		return false
	}
	if _, port, err := net.SplitHostPort(document.Listen); err != nil || port == "" {
		return false
	}
	if document.FormatVersion != 1 || document.PID <= 0 || document.StartedAt.IsZero() || document.Pairing.Until.IsZero() {
		return false
	}
	switch document.Pairing.State {
	case "code":
		const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
		return len(document.Pairing.Code) == 8 &&
			strings.IndexFunc(document.Pairing.Code, func(c rune) bool { return !strings.ContainsRune(alphabet, c) }) == -1
	case "locked", "unavailable":
		return document.Pairing.Code == ""
	default:
		return false
	}
}
