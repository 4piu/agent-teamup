package webui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

const serverLockFile = "webui-server.lock"

func acquireServerLock(_, projectID string) (func(), error) {
	release, err := lockProjectFile(projectID, serverLockFile, windows.LOCKFILE_FAIL_IMMEDIATELY)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return nil, errServerRunning
	}
	return release, err
}

func projectLockDirectory(projectID string) (string, error) {
	if !validProjectID(projectID) {
		return "", errors.New("invalid project ID for Web UI locks")
	}
	base := os.Getenv("LOCALAPPDATA")
	if !filepath.IsAbs(base) {
		return "", errors.New("LOCALAPPDATA must name an absolute directory")
	}
	return filepath.Join(base, "Teamup", "locks", projectID), nil
}

func lockProjectFile(projectID, name string, flags uint32) (func(), error) {
	directory, err := projectLockDirectory(projectID)
	if err != nil {
		return nil, err
	}
	// The core prepares the lock directory before launch.
	file, err := project.OpenStateFile(filepath.Join(directory, name), windows.GENERIC_READ|windows.GENERIC_WRITE, windows.OPEN_ALWAYS)
	if err != nil {
		return nil, err
	}
	handle := windows.Handle(file.Fd())
	// Match the core's byte range in internal/localruntime.LockFile.
	offset := windows.Overlapped{OffsetHigh: 0x7fffffff}
	if err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK|flags, 0, 1, 0, &offset); err != nil {
		_ = file.Close()
		return nil, err
	}
	return sync.OnceFunc(func() {
		_ = windows.UnlockFileEx(handle, 0, 1, 0, &offset)
		_ = file.Close()
	}), nil
}

// Delete takes the same server lock. Check the binding with the lock held
// before opening any project state for writing.
func validateProjectAfterServerLock(bootstrap ClientBootstrap) error {
	path := filepath.Join(bootstrap.ProjectRoot, ".teamup", "project.json")
	const invalid = "Web UI project binding is missing or no longer matches the launcher"
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%s: %w", invalid, err)
	}
	if !info.Mode().IsRegular() {
		return errors.New(invalid)
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("%s: %w", invalid, err)
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return fmt.Errorf("%s: %w", invalid, err)
	}
	if !info.Mode().IsRegular() {
		return errors.New(invalid)
	}
	if err := checkBindingProject(file, bootstrap.ProjectID); err != nil {
		return fmt.Errorf("%s: %w", invalid, err)
	}
	return nil
}

func checkBindingProject(reader io.Reader, projectID string) error {
	const maxBindingBytes = 4096
	data, err := io.ReadAll(io.LimitReader(reader, maxBindingBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxBindingBytes {
		return errors.New("binding exceeds size limit")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	open, err := decoder.Token()
	if err != nil || open != json.Delim('{') {
		return errors.New("binding must be one JSON object")
	}

	var formatVersion int
	var boundProjectID string
	fields := map[json.Token]any{
		"format_version": &formatVersion,
		"project_id":     &boundProjectID,
	}
	seen := make(map[json.Token]bool, len(fields))
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return err
		}
		destination, known := fields[key]
		if !known {
			return fmt.Errorf("unknown binding field %q", key)
		}
		if seen[key] {
			return fmt.Errorf("duplicate binding field %q", key)
		}
		if err := decoder.Decode(destination); err != nil {
			return fmt.Errorf("decode binding field %q: %w", key, err)
		}
		seen[key] = true
	}
	close, err := decoder.Token()
	if err != nil || close != json.Delim('}') {
		return errors.New("binding object is not closed")
	}
	if len(seen) != len(fields) {
		return errors.New("binding is missing required fields")
	}
	if err := requireJSONEOF(decoder); err != nil {
		return err
	}
	if formatVersion != 1 {
		return fmt.Errorf("unsupported binding format version %d", formatVersion)
	}
	if boundProjectID != projectID {
		return errors.New("binding project ID does not match")
	}
	return nil
}
