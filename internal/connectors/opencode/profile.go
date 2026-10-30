// Package opencode implements the project-plugin OpenCode connector profile.
package opencode

const (
	AdapterID        = "teamup.opencode"
	AdapterVersion   = "1"
	SubjectNamespace = "opencode"
)

type NativeRoute struct {
	Route           string `json:"route"`
	SuccessBoundary string `json:"success_boundary"`
}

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
	AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
	Harness: "OpenCode", HarnessVersion: "2.0.22", Platform: "linux/amd64",
	Surface:        "persistent root-session project plugin; own sessions land mail through the plugin, managed sessions return in P6-3",
	EvidenceStatus: "own-session landing verified (P4d-own); managed route staged to P6-3", EvidenceDate: "2026-10-30",
}

func Evidence() ProfileEvidence {
	evidence := profileEvidence
	evidence.NativeRoutes = append([]NativeRoute(nil), profileEvidence.NativeRoutes...)
	return evidence
}
