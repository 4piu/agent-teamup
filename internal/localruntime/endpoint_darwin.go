package localruntime

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/4piu/agent-teamup/internal/identity"
)

const (
	socketPrefix = "teamup-v1-"
	socketSuffix = ".sock"
)

var darwinUserTempDir = sync.OnceValues(func() (string, error) {
	output, err := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR").Output()
	if err != nil {
		return "", fmt.Errorf("local runtime: find user temp folder: %w", err)
	}
	dir := strings.TrimSuffix(string(output), "\n")
	if !strings.HasSuffix(dir, "/") || !filepath.IsAbs(dir) || strings.IndexByte(dir, 0) >= 0 {
		return "", errors.New("local runtime: invalid user temp folder from getconf")
	}
	return dir, nil
})

// Endpoint returns the deterministic filesystem socket for this project and user.
func Endpoint(projectID string, euid int) (string, error) {
	dir, err := darwinUserTempDir()
	if err != nil {
		return "", err
	}
	return endpointInTempDir(projectID, euid, dir)
}

func endpointInTempDir(projectID string, euid int, dir string) (string, error) {
	if err := identity.Validate(projectID, "prj"); err != nil {
		return "", fmt.Errorf("local runtime: invalid project ID: %w", err)
	}
	folder := filepath.Clean(dir)
	info, err := os.Lstat(folder)
	if err != nil || !privateUserTempDir(info, euid) {
		return "", fmt.Errorf("local runtime: user temp folder %s must be owned by you with mode 0700", folder)
	}
	path := filepath.Join(folder, socketPrefix+projectID+socketSuffix)
	if len(path) > 103 {
		return "", fmt.Errorf("local runtime: socket path is longer than 103 bytes: %s", path)
	}
	return path, nil
}

func privateUserTempDir(info os.FileInfo, euid int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(euid) && info.Mode() == os.ModeDir|0o700
}

// ValidateEndpoint checks the exact path for the selected project and user.
func ValidateEndpoint(projectID string, euid int, path string) error {
	want, err := Endpoint(projectID, euid)
	if err != nil {
		return err
	}
	if path != want {
		return fmt.Errorf("local runtime: Unix socket path %q does not match project and effective UID", path)
	}
	return nil
}

// ValidateSocketPath checks a room socket when only its advertised path is known.
func ValidateSocketPath(path string) error {
	if len(path) > 103 {
		return fmt.Errorf("local runtime: socket path is longer than 103 bytes: %s", path)
	}
	name, hasPrefix := strings.CutPrefix(filepath.Base(path), socketPrefix)
	id, hasSuffix := strings.CutSuffix(name, socketSuffix)
	if !hasPrefix || !hasSuffix {
		return errors.New("local runtime: invalid Unix socket path")
	}
	return ValidateEndpoint(id, os.Geteuid(), path)
}
