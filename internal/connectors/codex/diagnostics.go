package codex

import (
	"bytes"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/pelletier/go-toml/v2"
)

// InstallState is the bounded result of inspecting the project bootstrap.
type InstallState string

const (
	InstallInstalled    InstallState = "installed"
	InstallNotInstalled InstallState = "not_installed"
	InstallInvalid      InstallState = "invalid"
)

// QueueSuccessBoundary is the exact success claim advertised by this profile.
const QueueSuccessBoundary = "Codex durably accepted one queued submission for this exact thread; model execution is not implied."

// MethodEvidence is one delivery method backed by the exact harness profile.
type MethodEvidence struct {
	MethodID        string `json:"method_id"`
	ContractVersion int64  `json:"contract_version"`
	SuccessBoundary string `json:"success_boundary"`
}

// ProfileEvidence describes the exact harness profile supported by this
// adapter. It is static compatibility evidence, not a probe of an installed
// harness executable.
type ProfileEvidence struct {
	AdapterID        string           `json:"adapter_id"`
	AdapterVersion   string           `json:"adapter_version"`
	SubjectNamespace string           `json:"subject_namespace"`
	Harness          string           `json:"harness"`
	HarnessVersion   string           `json:"harness_version"`
	Platform         string           `json:"platform"`
	Surface          string           `json:"surface"`
	EvidenceStatus   string           `json:"evidence_status"`
	EvidenceDate     string           `json:"evidence_date"`
	Methods          []MethodEvidence `json:"methods"`
}

var profileEvidence = ProfileEvidence{
	AdapterID:        AdapterID,
	AdapterVersion:   AdapterVersion,
	SubjectNamespace: SubjectNamespace,
	Harness:          "Codex CLI",
	HarnessVersion:   "0.153.4",
	Platform:         "linux/amd64",
	Surface:          "root conversations",
	EvidenceStatus:   "passing",
	EvidenceDate:     "2026-09-20",
	Methods: []MethodEvidence{{
		MethodID:        QueueMethodID,
		ContractVersion: 1,
		SuccessBoundary: QueueSuccessBoundary,
	}},
}

// Evidence returns an independent copy of the exact supported profile.
func Evidence() ProfileEvidence {
	evidence := profileEvidence
	evidence.Methods = append([]MethodEvidence(nil), profileEvidence.Methods...)
	return evidence
}

// InspectBootstrap classifies the project-local Teamup bootstrap without
// changing files or executing Codex. Local parser and filesystem details are
// deliberately collapsed into the stable invalid state.
func InspectBootstrap(projectRoot string) InstallState {
	if !filepath.IsAbs(projectRoot) {
		return InstallInvalid
	}
	projectRoot, err := filepath.EvalSymlinks(projectRoot)
	if err != nil || !safeBootstrapTree(projectRoot) {
		return InstallInvalid
	}
	config := inspectManagedConfig(projectRoot, filepath.Join(projectRoot, ".codex", "config.toml"))
	hook := inspectAttachHook(filepath.Join(projectRoot, ".codex", "hooks.json"))
	if config == InstallNotInstalled && hook == InstallNotInstalled {
		return InstallNotInstalled
	}
	if config == InstallInstalled && hook == InstallInstalled {
		return InstallInstalled
	}
	return InstallInvalid
}

func safeBootstrapTree(projectRoot string) bool {
	root, err := os.Lstat(projectRoot)
	if err != nil || !root.IsDir() || root.Mode()&os.ModeSymlink != 0 {
		return false
	}
	directory, err := os.Lstat(filepath.Join(projectRoot, ".codex"))
	if os.IsNotExist(err) {
		return true
	}
	return err == nil && directory.IsDir() && directory.Mode()&os.ModeSymlink == 0
}

func inspectManagedConfig(projectRoot, path string) InstallState {
	data, _, existed, err := readBootstrapFile(path)
	if err != nil {
		return InstallInvalid
	}
	if !existed {
		return InstallNotInstalled
	}
	base, found, err := removeManagedConfigBlock(data)
	if err != nil {
		return InstallInvalid
	}
	if !found {
		if _, err := renderCodexConfig(data, "", "", "", "", false); err != nil {
			return InstallInvalid
		}
		return InstallNotInstalled
	}
	executable, codexExecutable, expectedRoomID, ok := managedExecutables(data)
	if !ok || (executable != "teamup" && !filepath.IsAbs(executable)) || !filepath.IsAbs(codexExecutable) || identity.Validate(expectedRoomID, "prj") != nil {
		return InstallInvalid
	}
	expected, err := renderCodexConfig(base, projectRoot, executable, codexExecutable, expectedRoomID, true)
	if err != nil || !bytes.Equal(data, expected) {
		return InstallInvalid
	}
	return InstallInstalled
}

func managedExecutables(data []byte) (string, string, string, bool) {
	var document map[string]any
	if err := toml.Unmarshal(data, &document); err != nil {
		return "", "", "", false
	}
	servers, ok := document["mcp_servers"].(map[string]any)
	if !ok {
		return "", "", "", false
	}
	server, ok := servers[mcpServerName].(map[string]any)
	if !ok {
		return "", "", "", false
	}
	executable, ok := server["command"].(string)
	if !ok {
		return "", "", "", false
	}
	arguments, ok := server["args"].([]any)
	if !ok || len(arguments) != 7 || arguments[0] != "connector" || arguments[1] != "codex" || arguments[2] != "mcp" || arguments[3] != "--codex-bin" || arguments[5] != "--expected-room-id" {
		return "", "", "", false
	}
	codexExecutable, ok := arguments[4].(string)
	if !ok {
		return "", "", "", false
	}
	expectedRoomID, ok := arguments[6].(string)
	return executable, codexExecutable, expectedRoomID, ok
}

func inspectAttachHook(path string) InstallState {
	data, _, existed, err := readBootstrapFile(path)
	if err != nil {
		return InstallInvalid
	}
	if !existed {
		return InstallNotInstalled
	}
	withoutHook, err := renderCodexHooks(data, false)
	if err != nil {
		return InstallInvalid
	}
	if bytes.Equal(data, withoutHook) {
		return InstallNotInstalled
	}
	return InstallInstalled
}
