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

// NativeRoute is one native route recorded in the harness profile
// evidence. It describes historical evidence, not a sender-selectable method.
type NativeRoute struct {
	Route           string `json:"route"`
	SuccessBoundary string `json:"success_boundary"`
}

// ProfileEvidence describes the route and its evidence limits. Version and
// date identify the historical native baseline, not a probe of the installed
// executable or a qualification of the current mailbox route.
type ProfileEvidence struct {
	AdapterID        string        `json:"adapter_id"`
	AdapterVersion   string        `json:"adapter_version"`
	SubjectNamespace string        `json:"subject_namespace"`
	Harness          string        `json:"harness"`
	HarnessVersion   string        `json:"harness_version"`
	Platform         string        `json:"platform"`
	Surface          string        `json:"surface"`
	EvidenceStatus   string        `json:"evidence_status"`
	EvidenceDate     string        `json:"evidence_date"`
	NativeRoutes     []NativeRoute `json:"native_routes"`
}

// Profile evidence records the verified landing route and staged managed route.
var profileEvidence = ProfileEvidence{
	AdapterID:        AdapterID,
	AdapterVersion:   AdapterVersion,
	SubjectNamespace: SubjectNamespace,
	Harness:          "Codex CLI",
	HarnessVersion:   "0.153.4",
	Platform:         "linux/amd64",
	Surface:          "root conversations; the Teamup connector lands mail (own sessions through the native queue; managed sessions return in P6-2a)",
	EvidenceStatus:   "own-session landing verified (P4b-own); managed route staged to P6-2a",
	EvidenceDate:     "2026-10-30",
}

// Evidence returns an independent copy of the profile and its evidence limits.
func Evidence() ProfileEvidence {
	evidence := profileEvidence
	evidence.NativeRoutes = append([]NativeRoute(nil), profileEvidence.NativeRoutes...)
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

// inspectAttachHook reports installed only when the hooks file is exactly the
// install rendering: all four Teamup groups in their current shape (CW-8).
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
	withHooks, err := renderCodexHooks(data, true)
	if err != nil || !bytes.Equal(data, withHooks) {
		return InstallInvalid
	}
	return InstallInstalled
}
