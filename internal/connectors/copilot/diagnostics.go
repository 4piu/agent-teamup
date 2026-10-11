package copilot

import "path/filepath"

// InstallState is the bounded result of inspecting the project bootstrap.
type InstallState string

const (
	InstallInstalled    InstallState = "installed"
	InstallNotInstalled InstallState = "not_installed"
	InstallInvalid      InstallState = "invalid"
)

// EnqueueWakeBoundary describes submission, not a mailbox acknowledgment.
const EnqueueWakeBoundary = "The extension submits a content-free wake-up through session.send in enqueue mode. Submission is not proof the agent read its inbox; no native message receipt is reported."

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
// Evidence: runWakes and the extension tests pass summaries to session.send
// in enqueue mode; the listed native version/date are historical evidence.
// Alternative: retain "passing" and a native-message receipt claim for the
// removed route. Cost: a live mailbox qualification remains outstanding.
var profileEvidence = ProfileEvidence{
	AdapterID:        AdapterID,
	AdapterVersion:   AdapterVersion,
	SubjectNamespace: SubjectNamespace,
	Harness:          "GitHub Copilot CLI",
	HarnessVersion:   "1.0.86",
	Platform:         "linux/amd64",
	Surface:          "foreground root sessions with content-free mailbox wake-ups",
	EvidenceStatus:   "historical native profile only; mailbox wake-up not live-verified",
	EvidenceDate:     "2026-09-21",
	NativeRoutes: []NativeRoute{{
		Route:           EnqueueWakeRouteID,
		SuccessBoundary: EnqueueWakeBoundary,
	}},
}

// Evidence returns an independent copy of the profile and its evidence limits.
func Evidence() ProfileEvidence {
	evidence := profileEvidence
	evidence.NativeRoutes = append([]NativeRoute(nil), profileEvidence.NativeRoutes...)
	return evidence
}

// InspectBootstrap classifies the project-local Teamup bootstrap without
// changing files or executing Copilot. Local parser and filesystem details are
// deliberately collapsed into the stable invalid state.
func InspectBootstrap(projectRoot string) InstallState {
	if !filepath.IsAbs(projectRoot) {
		return InstallInvalid
	}
	path := filepath.Join(projectRoot, filepath.FromSlash(extensionRelativePath))
	data, _, existed, err := readExtension(projectRoot, path)
	if err != nil {
		return InstallInvalid
	}
	if !existed {
		return InstallNotInstalled
	}
	if _, owned := ownedExtensionExecutable(data); !owned {
		return InstallInvalid
	}
	return InstallInstalled
}
