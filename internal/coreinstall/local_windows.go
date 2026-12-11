package coreinstall

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/4piu/agent-teamup/internal/project"
)

func ownedExecutable(path string, info os.FileInfo) error {
	if !info.Mode().IsRegular() || !strings.EqualFold(filepath.Ext(path), ".exe") {
		return errors.New("must be a regular .exe file")
	}
	return project.CheckPrivatePath(path, false)
}

func secureBinDir(path string) error {
	if err := project.MakePrivateDirectoryIfAbsent(filepath.Dir(path)); err != nil {
		return err
	}
	return project.MakePrivateDirectoryIfAbsent(path)
}

func syncDir(string) error { return nil }

func coreBackupPattern() string { return ".teamup-backup-*.exe" }
