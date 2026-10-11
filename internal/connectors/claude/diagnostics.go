package claude

type NativeRoute struct {
	Route           string `json:"route"`
	SuccessBoundary string `json:"success_boundary"`
}

type ProfileEvidence struct {
	AdapterID               string        `json:"adapter_id"`
	AdapterVersion          string        `json:"adapter_version"`
	SubjectNamespace        string        `json:"subject_namespace"`
	Harness                 string        `json:"harness"`
	HarnessVersion          string        `json:"harness_version"`
	Platform                string        `json:"platform"`
	Surface                 string        `json:"surface"`
	EvidenceStatus          string        `json:"evidence_status"`
	EvidenceDate            string        `json:"evidence_date"`
	MessagingEvidenceStatus string        `json:"messaging_evidence_status"`
	NativeRoutes            []NativeRoute `json:"native_routes"`
}

var profileEvidence = ProfileEvidence{
	AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
	Harness: "Claude Code", HarnessVersion: "2.1.278", Platform: "linux/amd64",
	Surface: "managed stream-JSON conversations (queue) and project MCP BYOC conversations (native session messaging when available, pull-only fallback, opt-in tmux compatibility submit)", EvidenceStatus: "passing", EvidenceDate: "2026-09-22",
	MessagingEvidenceStatus: "Mailbox wake-ups are unit-tested; the UserPromptSubmit hook's unread context was observed with Claude Code 2.1.288. Live wake-up verification per route is pending.",
	NativeRoutes: []NativeRoute{
		{Route: QueueMethodID, SuccessBoundary: QueueSuccessBoundary},
		{Route: SessionMessageMethodID, SuccessBoundary: SessionMessageSuccessBoundary},
		{Route: CompatibilityMethodID, SuccessBoundary: CompatibilitySuccessBoundary},
	},
}

func Evidence() ProfileEvidence {
	evidence := profileEvidence
	evidence.NativeRoutes = append([]NativeRoute(nil), profileEvidence.NativeRoutes...)
	return evidence
}
