package claude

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

// Decision: report the wake routes with the evidence that exists for them.
// Serves: diagnostics that never present the removed delivery receipts as
// wake-up proof. Evidence: each route's wake-up submission is unit-tested,
// and the UserPromptSubmit hook's unread context was observed live with Claude
// Code 2.1.288. Alternative: keep the 2.1.278 "passing" delivery evidence,
// which proved a removed content-delivery route. Cost: no route reports a
// live wake-up result until an account-backed gate runs.
var profileEvidence = ProfileEvidence{
	AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
	Harness: "Claude Code", HarnessVersion: "2.1.288", Platform: "linux/amd64",
	Surface:        "managed stream-JSON conversations (queue) and project MCP BYOC conversations (native session messaging when available, pull-only fallback, opt-in tmux compatibility submit); native routes submit content-free mailbox wake-ups, and the pull-only fallback submits nothing",
	EvidenceStatus: "unit-tested wake routes; hook unread context observed live (no live wake-up run)", EvidenceDate: "2026-10-11",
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
