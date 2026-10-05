package copilot

import "path/filepath"

// InstallState is the bounded result of inspecting the project bootstrap.
type InstallState string

const (
	InstallInstalled    InstallState = "installed"
	InstallNotInstalled InstallState = "not_installed"
	InstallInvalid      InstallState = "invalid"
)

// EnqueueSuccessBoundary is the exact success claim advertised by this profile.
const EnqueueSuccessBoundary = "Copilot accepted one queued user message for this exact session and returned its native message ID; model execution is not implied."

// NativeRoute is one native delivery route recorded in the harness profile
// evidence. It describes historical evidence, not a sender-selectable method.
type NativeRoute struct {
	Route           string `json:"route"`
	SuccessBoundary string `json:"success_boundary"`
}

// ProfileEvidence describes the exact harness profile supported by this
// adapter. It is static compatibility evidence, not a probe of an installed
// harness executable.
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

var profileEvidence = ProfileEvidence{
	AdapterID:        AdapterID,
	AdapterVersion:   AdapterVersion,
	SubjectNamespace: SubjectNamespace,
	Harness:          "GitHub Copilot CLI",
	HarnessVersion:   "1.0.86",
	Platform:         "linux/amd64",
	Surface:          "foreground root sessions",
	EvidenceStatus:   "passing",
	EvidenceDate:     "2026-09-21",
	NativeRoutes: []NativeRoute{{
		Route:           EnqueueMethodID,
		SuccessBoundary: EnqueueSuccessBoundary,
	}},
}

// Evidence returns an independent copy of the exact supported profile.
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
