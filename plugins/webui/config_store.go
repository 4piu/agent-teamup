package webui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/project"
)

// Decision: share the directory lock and atomic replacement for pictures and
// aliases. Serves: project preferences without lost edits or partial reads.
// Evidence: pictures already use this path. Alternative: duplicate helpers;
// cost: both preferences depend on this small config store.

// An absent file leaves the caller's defaults alone. An existing file must
// contain exactly one valid object; it is never reset on a read error.
func readConfigDocument(path, description string, target any, valid func() bool) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' || decoder.Decode(target) != nil || requireJSONEOF(decoder) != nil || !valid() {
		return fmt.Errorf("%s is not a valid %s; fix or remove it", path, description)
	}
	return nil
}

// Readers see either the old or the new document, never a partial write.
func writeConfigDocument(path string, document any) error {
	data, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return err
	}
	temporary, err := project.CreatePrivateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err := temporary.Write(append(data, '\n')); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}

// Serialize read/compare/write in this launcher and between launchers using
// the same project config directory. The returned unlock owns both locks.
func (launcher *launcher) lockConfig() (func(), error) {
	launcher.configMu.Lock()
	directory := *launcher.bootstrap.ConfigPath
	if err := project.MakePrivateDirectoryTree(directory); err != nil {
		launcher.configMu.Unlock()
		return nil, fmt.Errorf("cannot create %s: %w", directory, err)
	}
	unlock, err := lockDirectory(directory, launcher.bootstrap.ProjectID)
	if err != nil {
		launcher.configMu.Unlock()
		return nil, fmt.Errorf("cannot lock %s: %w", directory, err)
	}
	return func() { unlock(); launcher.configMu.Unlock() }, nil
}

func writeConfigError(writer http.ResponseWriter, status int, code, message string, current any) {
	writeConfigErrorDetails(writer, status, code, message, current, nil)
}

// writeConfigErrorDetails adds structured details to the error, such as the limit a request exceeded, so a page can name it
// in its own words instead of showing the message.
func writeConfigErrorDetails(writer http.ResponseWriter, status int, code, message string, current any, details map[string]any) {
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	failure := map[string]any{"code": code, "message": message}
	if details != nil {
		failure["details"] = details
	}
	body := map[string]any{"error": failure}
	if current != nil {
		body["current"] = current
	}
	_ = json.NewEncoder(writer).Encode(body)
}
