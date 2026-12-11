//go:build !windows

package coreinstall

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/project"
)

func ownedExecutable(_ string, info os.FileInfo) error {
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("isn't a regular file; point --binary at the program itself")
	}
	if info.Mode().Perm()&0o111 == 0 {
		return errors.New("isn't executable; mark it executable first")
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
