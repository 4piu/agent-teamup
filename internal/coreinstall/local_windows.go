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
	if err := project.MakePrivateDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	return project.MakePrivateDirectory(path)
}

func syncDir(string) error { return nil }

func checkRecovery(path string, info os.FileInfo) error {
	if info.Size() > 4096 {
		return errors.New("unsafe core install recovery record")
	}
	return project.CheckPrivatePath(path, false)
}

func coreBackupPattern() string { return ".teamup-backup-*.exe" }
