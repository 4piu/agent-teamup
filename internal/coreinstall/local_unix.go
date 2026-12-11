//go:build !windows

package coreinstall

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/4piu/agent-teamup/internal/project"
)

func ownedExecutable(_ string, info os.FileInfo) error {
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("must be a regular file, not a symlink")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return errors.New("must be owned by current user")
	}
	if info.Mode().Perm()&0o022 != 0 {
		return errors.New("must not be writable by group or others")
	}
	if info.Mode().Perm()&0o111 == 0 {
		return errors.New("must be executable")
	}
	return nil
}

func secureBinDir(path string) error {
	if err := project.MakePrivateDirectoryIfAbsent(filepath.Dir(path)); err != nil {
		return err
	}
	return project.MakePrivateDirectoryIfAbsent(path)
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func coreBackupPattern() string { return ".teamup-backup-" }
