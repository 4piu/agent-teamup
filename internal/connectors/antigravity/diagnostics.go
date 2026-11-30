package antigravity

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

// Profile evidence for `teamup diagnostics` (AB-20).
var profileEvidence = ProfileEvidence{
	AdapterID: ByocAdapterID, AdapterVersion: ByocAdapterVersion, SubjectNamespace: "antigravity",
	Harness: "Antigravity", HarnessVersion: "1.5.19", Platform: "linux/amd64",
	Surface:        "person-run Antigravity CLI conversations (project MCP server and hooks; mail landed by tmux input or by the connector's hook answers)",
	EvidenceStatus: "probe verified (AT-345)", EvidenceDate: "2026-11-29",
	NativeRoutes: []NativeRoute{
		{Route: "tmux", SuccessBoundary: "A Teamup hook saw the batch header in the prompt Antigravity started."},
		{Route: "hooks", SuccessBoundary: "A Teamup hook saw Antigravity run the injected mail."},
	},
}

func Evidence() ProfileEvidence {
	evidence := profileEvidence
	evidence.NativeRoutes = append([]NativeRoute(nil), profileEvidence.NativeRoutes...)
	return evidence
}
