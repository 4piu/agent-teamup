package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// connectorManagerExecutable selects the stable project-aware launcher for
// harness config. The manager passes its own path when delegating to core;
// direct core invocation uses the ordinary PATH command.
func connectorManagerExecutable(projectRoot string) (string, error) {
	selected := os.Getenv("TEAMUP_MANAGER_EXECUTABLE")
	if selected == "" {
		return "teamup", nil
	}
	if !filepath.IsAbs(selected) || filepath.Clean(selected) != selected {
		return "", errors.New("Teamup manager executable must be an absolute clean path")
	}
	projectCore := filepath.Join(projectRoot, ".teamup", "programs", "core", "teamup-core")
	if selected == projectCore {
		return "", errors.New("project-local teamup-core cannot be used as the Teamup manager")
	}
	info, err := os.Stat(selected)
	if err != nil {
		return "", fmt.Errorf("inspect Teamup manager executable: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", errors.New("Teamup manager executable is not a regular executable")
	}
	if coreInfo, err := os.Stat(projectCore); err == nil && os.SameFile(info, coreInfo) {
		return "", errors.New("project-local teamup-core cannot be used as the Teamup manager")
	}
	return selected, nil
}
