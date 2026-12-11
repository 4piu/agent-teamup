//go:build !windows

package plugins

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func openManifest(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("open plugin manifest: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	opened := false
	defer func() {
		if !opened {
			file.Close()
		}
	}()
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return nil, fmt.Errorf("inspect plugin manifest: %w", err)
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return nil, errors.New("plugin manifest is not a regular file")
	}
	if stat.Uid != uint32(os.Geteuid()) {
		return nil, errors.New("plugin manifest is not owned by the effective user")
	}
	if stat.Mode&0o022 != 0 {
		return nil, errors.New("plugin manifest is group/world writable")
	}
	if stat.Size < 1 || stat.Size > MaxManifestBytes {
		return nil, fmt.Errorf("plugin manifest size must be between 1 and %d bytes", MaxManifestBytes)
	}
	opened = true
	return file, nil
}

func checkManifestExecutable(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect executable: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errors.New("executable is not a regular file")
	}
	if info.Mode().Perm()&0o022 != 0 {
		return errors.New("executable is group/world writable")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("cannot determine executable ownership")
	}
	if !trustedExecutableOwner(stat.Uid, uint32(os.Geteuid())) {
		return errors.New("executable is not owned by the effective user or root")
	}
	if !executableByCurrentUser(info.Mode().Perm(), stat) {
		return errors.New("entrypoint is not executable by the effective user")
	}
	return nil
}

func trustedExecutableOwner(owner, effectiveUser uint32) bool {
	return owner == effectiveUser || owner == 0
}

// Check the requested path to detect linked directories inside .teamup,
// then also check the resolved path if it points inside plugin state.
func validateTrustedPathAncestors(requested, resolved string) error {
	if err := validatePluginStateAncestors(requested); err != nil || requested == resolved {
		return err
	}
	return validatePluginStateAncestors(resolved)
}

func validatePluginStateAncestors(path string) error {
	start := filepath.Dir(path)
	boundary := start
	for filepath.Base(boundary) != ".teamup" {
		parent := filepath.Dir(boundary)
		if parent == boundary {
			return nil
		}
		boundary = parent
	}

	effectiveUser := uint32(os.Geteuid())
	for directory := start; ; directory = filepath.Dir(directory) {
		info, err := os.Lstat(directory)
		if err != nil {
			return fmt.Errorf("inspect ancestor %q: %w", directory, err)
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.IsDir() {
			return fmt.Errorf("ancestor %q is not a real directory", directory)
		}
		if !trustedExecutableOwner(stat.Uid, effectiveUser) {
			return &PathPermissionError{Folder: directory, ForeignOwner: true}
		}
		if info.Mode().Perm()&0o022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return &PathPermissionError{Folder: directory}
		}
		if directory == boundary {
			return nil
		}
	}
}

func executableByCurrentUser(mode os.FileMode, stat *syscall.Stat_t) bool {
	if stat.Uid == uint32(os.Geteuid()) {
		return mode&0o100 != 0
	}
	if stat.Gid == uint32(os.Getegid()) && mode&0o010 != 0 {
		return true
	}
	groups, err := os.Getgroups()
	if err == nil && mode&0o010 != 0 {
		for _, group := range groups {
			if uint32(group) == stat.Gid {
				return true
			}
		}
	}
	return mode&0o001 != 0
}
