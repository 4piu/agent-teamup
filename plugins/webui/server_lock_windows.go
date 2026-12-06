package webui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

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
	// The core prepares and validates the private directory before launch.
	file, err := os.OpenFile(filepath.Join(directory, name), os.O_RDWR|os.O_CREATE, 0o600)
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
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("%s: %w", invalid, err)
	}
	if !strings.EqualFold(path, resolved) {
		return errors.New(invalid)
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("%s: %w", invalid, err)
	}
	defer file.Close()
	const maxBindingBytes = 4096
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("%s: %w", invalid, err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxBindingBytes {
		return errors.New(invalid)
	}
	var binding struct {
		FormatVersion int    `json:"format_version"`
		ProjectID     string `json:"project_id"`
	}
	decoder := json.NewDecoder(io.LimitReader(file, maxBindingBytes+1))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&binding); err != nil || requireJSONEOF(decoder) != nil ||
		binding.FormatVersion != 1 || binding.ProjectID != bootstrap.ProjectID {
		return errors.New(invalid)
	}
	return nil
}
