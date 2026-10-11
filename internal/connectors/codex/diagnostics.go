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

// QueueWakeBoundary describes submission, not a mailbox acknowledgment.
const QueueWakeBoundary = "A content-free wake-up is submitted to this thread's native queue. This queued-only route does not start an idle turn, and submission is not proof the agent read its inbox."

// NativeRoute is one native wake route recorded in the harness profile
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

// Decision: identify the current wake route without promoting historical
// delivery evidence to a live mailbox result. Serves: truthful diagnostics.
// Evidence: mailboxWakes and its model-free routing tests submit summaries;
// the listed native version/date belong to the earlier queue profile.
// Alternative: retain "passing" and a durable receipt claim, which would
// describe removed behavior. Cost: live mailbox qualification stays explicit.
var profileEvidence = ProfileEvidence{
	AdapterID:        AdapterID,
	AdapterVersion:   AdapterVersion,
	SubjectNamespace: SubjectNamespace,
	Harness:          "Codex CLI",
	HarnessVersion:   "0.153.4",
	Platform:         "linux/amd64",
	Surface:          "root conversations with queued-only, content-free mailbox wake-ups",
	EvidenceStatus:   "historical native profile only; mailbox wake-up not live-verified",
	EvidenceDate:     "2026-09-20",
	NativeRoutes: []NativeRoute{{
		Route:           QueueWakeRouteID,
		SuccessBoundary: QueueWakeBoundary,
	}},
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
