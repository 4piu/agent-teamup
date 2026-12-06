package adapter

import (
	"path/filepath"
	"runtime"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

// ManagedConnectorProgram locates the same verified Windows core copy as
// the launcher. Unix connectors continue to run the pinned project core.
func ManagedConnectorProgram(root string) (string, error) {
	pinned := filepath.Join(root, ".teamup", "programs", "core", toolchain.ProgramName("teamup-core"))
	if runtime.GOOS != "windows" {
		return pinned, nil
	}
	if err := toolchain.VerifyCore(root, pinned); err != nil {
		return "", err
	}
	binding, err := project.ReadBinding(filepath.Join(root, ".teamup", "project.json"))
	if err != nil {
		return "", err
	}
	return toolchain.CoreForLaunch(root, binding.ProjectID, pinned)
}
