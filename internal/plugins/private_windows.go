package plugins

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func ensurePluginDirectory(path string, create bool) error {
	if create {
		return project.MakePrivateDirectory(path)
	}
	return project.CheckPrivatePath(path, true)
}

func privateLogPath(path string, info os.FileInfo) bool {
	return project.CheckPrivatePath(path, info.IsDir()) == nil
}

func validatePrivateReferenceDirectory(path string, _ os.FileInfo) error {
	return project.CheckPrivatePath(path, true)
}
func validatePrivateReferenceFile(path string, _ os.FileInfo) error {
	return project.CheckPrivatePath(path, false)
}

func openManifest(path string) (*os.File, error) {
	file, err := project.OpenPrivatePath(path, windows.GENERIC_READ, windows.OPEN_EXISTING, false)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if info.Size() < 1 || info.Size() > MaxManifestBytes {
		file.Close()
		return nil, fmt.Errorf("plugin manifest size must be between 1 and %d bytes", MaxManifestBytes)
	}
	return file, nil
}

func checkManifestExecutable(path string) error {
	if !strings.EqualFold(filepath.Ext(path), ".exe") {
		return errors.New("entrypoint is not a Windows executable")
	}
	return project.CheckPrivatePath(path, false)
}

func validateTrustedPathAncestors(_, path string) error {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if strings.EqualFold(filepath.Base(dir), ".teamup") {
			return project.CheckPrivatePath(dir, true)
		}
		if err := project.CheckStableDirectory(dir); err != nil {
			return err
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return nil
}
