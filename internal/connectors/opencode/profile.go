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

var profileEvidence = ProfileEvidence{
	AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
	Harness: "OpenCode", HarnessVersion: "2.0.10", Platform: "linux/amd64",
	Surface:        "persistent root-session project plugin with native queue, steer, and interrupt-and-steer delivery",
	EvidenceStatus: "passing", EvidenceDate: "2026-09-22", NativeRoutes: []NativeRoute{
		{Route: QueueMethodID, SuccessBoundary: "OpenCode durably admitted the exact message to the bound session queue."},
		{Route: SteerMethodID, SuccessBoundary: "OpenCode promoted the exact message as steering input for the bound session."},
		{Route: InterruptSteerMethodID, SuccessBoundary: "OpenCode admitted the exact steering message, requested interrupt-and-resume, and promoted that message; the receipt reports whether an active execution was interrupted."},
	},
}

func Evidence() ProfileEvidence {
	evidence := profileEvidence
	evidence.NativeRoutes = append([]NativeRoute(nil), profileEvidence.NativeRoutes...)
	return evidence
}
