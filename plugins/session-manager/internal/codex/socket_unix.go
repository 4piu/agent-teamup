//go:build linux || darwin

package codex

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

func validatePrivateUnixSocket(socketPath string) error {
	if socketPath == "" || !filepath.IsAbs(socketPath) || filepath.Clean(socketPath) != socketPath || len(socketPath) > maximumUnixSocketPath {
		return errors.New("App Server socket path must be short, canonical, and absolute")
	}
	parent := filepath.Dir(socketPath)
	if err := validatePrivateSocketDirectory(parent); err != nil {
		return errors.New("App Server socket directory must be private and owned by the current user")
	}
	socketInfo, err := os.Lstat(socketPath)
	if err != nil || !ownedByCurrentUser(socketInfo) {
		return errors.New("App Server endpoint must be a private Unix socket owned by the current user")
	}
	if socketInfo.Mode()&os.ModeSymlink != 0 {
		resolved, resolveErr := filepath.EvalSymlinks(socketPath)
		if resolveErr != nil || !filepath.IsAbs(resolved) || filepath.Clean(resolved) != resolved || resolved == socketPath ||
			validatePrivateSocketDirectory(filepath.Dir(resolved)) != nil {
			return errors.New("App Server socket link target must be in a private same-user directory")
		}
		socketInfo, err = os.Lstat(resolved)
	}
	if err != nil || socketInfo.Mode()&os.ModeSocket == 0 || socketInfo.Mode().Perm()&0o077 != 0 || !ownedByCurrentUser(socketInfo) {
		return errors.New("App Server endpoint must be a private Unix socket owned by the current user")
	}
	return nil
}

func validatePrivateSocketDirectory(parent string) error {
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil || resolved != parent {
		return errors.New("socket directory must be canonical")
	}
	info, err := os.Lstat(parent)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 || !ownedByCurrentUser(info) {
		return errors.New("socket directory must be private and owned by the current user")
	}
	return nil
}

func ownedByCurrentUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Getuid())
}

func createUnixRuntimeDirectory() (string, string, error) {
	directory, err := os.MkdirTemp("", "tu-sm-codex-ws.")
	if err != nil {
		return "", "", errors.New("create private Codex App Server directory")
	}
	if err = os.Chmod(directory, 0o700); err != nil {
		_ = os.Remove(directory)
		return "", "", errors.New("protect Codex App Server directory")
	}
	resolved, err := filepath.EvalSymlinks(directory)
	if err != nil || !filepath.IsAbs(resolved) || filepath.Clean(resolved) != resolved {
		_ = os.Remove(directory)
		return "", "", errors.New("canonicalize Codex App Server directory")
	}
	socketPath := filepath.Join(resolved, "app.sock")
	if len(socketPath) > maximumUnixSocketPath {
		_ = os.Remove(resolved)
		return "", "", errors.New("Codex App Server socket path is too long")
	}
	return resolved, socketPath, nil
}

func protectSocketWhenReady(socketPath string) error {
	info, err := os.Lstat(socketPath)
	switch {
	case err == nil:
		if !ownedByCurrentUser(info) {
			return errors.New("App Server endpoint is not owned by the current user")
		}
		if info.Mode()&os.ModeSocket == 0 && info.Mode()&os.ModeSymlink == 0 {
			return errors.New("App Server endpoint is not a Unix socket or private socket link")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// Do not chmod a link target before validating it. Codex's
			// private daemon socket is already created with private mode.
			return validatePrivateUnixSocket(socketPath)
		}
		if err = os.Chmod(socketPath, 0o600); err != nil {
			return errors.New("protect App Server Unix socket")
		}
		return validatePrivateUnixSocket(socketPath)
	default:
		return err
	}
}
