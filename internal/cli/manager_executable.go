package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

// connectorManagerExecutable selects the stable project-aware launcher for
// harness config. The manager passes its own path when delegating to core;
// direct core invocation resolves teamup on PATH to its absolute path and,
// when there is none, falls back to the bare command name.
func connectorManagerExecutable(projectRoot string) (string, error) {
	selected := os.Getenv("TEAMUP_MANAGER_EXECUTABLE")
	if selected == "" {
		if found, err := exec.LookPath("teamup"); err == nil {
			if absolute, err := filepath.Abs(found); err == nil {
				if runtime.GOOS != "windows" {
					return absolute, nil
				}
				selected = absolute
			}
		}
		if selected == "" {
			return "teamup", nil
		}
	}
	if !filepath.IsAbs(selected) || filepath.Clean(selected) != selected {
		return "", errors.New("Teamup manager executable must be an absolute clean path")
	}
	projectCore := filepath.Join(projectRoot, ".teamup", "programs", "core", toolchain.ProgramName("teamup-core"))
	if selected == projectCore || runtime.GOOS == "windows" && strings.EqualFold(filepath.Base(selected), "teamup-core.exe") {
		return "", errors.New("project-local teamup-core cannot be used as the Teamup manager")
	}
	info, err := os.Stat(selected)
	if err != nil {
		return "", fmt.Errorf("inspect Teamup manager executable: %w", err)
	}
	executable := info.Mode().Perm()&0o111 != 0
	if runtime.GOOS == "windows" {
		executable = strings.EqualFold(filepath.Ext(selected), ".exe")
	}
	if !info.Mode().IsRegular() || !executable {
		return "", errors.New("Teamup manager executable is not a regular executable")
	}
	if coreInfo, err := os.Stat(projectCore); err == nil && os.SameFile(info, coreInfo) {
		return "", errors.New("project-local teamup-core cannot be used as the Teamup manager")
	}
	return selected, nil
}
