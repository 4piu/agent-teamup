package claude

type MethodEvidence struct {
	MethodID        string `json:"method_id"`
	ContractVersion int64  `json:"contract_version"`
	SuccessBoundary string `json:"success_boundary"`
}

type ProfileEvidence struct {
	AdapterID               string           `json:"adapter_id"`
	AdapterVersion          string           `json:"adapter_version"`
	SubjectNamespace        string           `json:"subject_namespace"`
	Harness                 string           `json:"harness"`
	HarnessVersion          string           `json:"harness_version"`
	Platform                string           `json:"platform"`
	Surface                 string           `json:"surface"`
	EvidenceStatus          string           `json:"evidence_status"`
	EvidenceDate            string           `json:"evidence_date"`
	MessagingEvidenceStatus string           `json:"messaging_evidence_status"`
	Methods                 []MethodEvidence `json:"methods"`
}

var profileEvidence = ProfileEvidence{
	AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
	Harness: "Claude Code", HarnessVersion: "2.1.278", Platform: "linux/amd64",
	Surface: "managed stream-JSON conversations (queue) and project MCP BYOC conversations (native session messaging when available, pull-only fallback, opt-in tmux compatibility submit)", EvidenceStatus: "passing", EvidenceDate: "2026-09-22",
	MessagingEvidenceStatus: "Grouped input and receipt recovery are unit-tested; live grouped-input verification is pending. Historical passing evidence describes native primitives only.",
	Methods: []MethodEvidence{
		{MethodID: QueueMethodID, ContractVersion: 1, SuccessBoundary: QueueSuccessBoundary},
		{MethodID: SessionMessageMethodID, ContractVersion: 1, SuccessBoundary: SessionMessageSuccessBoundary},
		{MethodID: CompatibilityMethodID, ContractVersion: 1, SuccessBoundary: CompatibilitySuccessBoundary},
	},
}

func Evidence() ProfileEvidence {
	evidence := profileEvidence
	evidence.Methods = append([]MethodEvidence(nil), profileEvidence.Methods...)
	return evidence
}
