// Package opencode implements the project-plugin OpenCode connector profile.
package opencode

const (
	AdapterID        = "teamup.opencode"
	AdapterVersion   = "1"
	SubjectNamespace = "opencode-session-v1"
)

type MethodEvidence struct {
	MethodID        string `json:"method_id"`
	ContractVersion int64  `json:"contract_version"`
	SuccessBoundary string `json:"success_boundary"`
}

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
	AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
	Harness: "OpenCode", HarnessVersion: "2.0.10", Platform: "linux/amd64",
	Surface:        "project-plugin pull-on-call conversations (no inbound delivery)",
	EvidenceStatus: "passing", EvidenceDate: "2026-09-22", Methods: []MethodEvidence{},
}

func Evidence() ProfileEvidence {
	evidence := profileEvidence
	evidence.Methods = append([]MethodEvidence(nil), profileEvidence.Methods...)
	return evidence
}
