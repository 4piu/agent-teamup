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

// Decision: report the wake routes with the evidence that exists for them.
// Serves: diagnostics that never claim a native receipt or a model-run proof.
// Evidence: the installed OpenCode 2.0.22 build's embedded source, checked
// model-free by TestLiveOpenCodeWakeSourceEvidence: the plugin's session.prompt
// admits one inbox item with the given delivery and wakes the session runner,
// which starts a run when idle and promotes steer items between steps and
// queue items after the turn. Alternative: keep the 2.0.10 delivery-receipt
// claims, which describe a removed route. Cost: no live wake-up result is
// reported until an account-backed gate runs.
var profileEvidence = ProfileEvidence{
	AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
	Harness: "OpenCode", HarnessVersion: "2.0.22", Platform: "linux/amd64",
	Surface:        "persistent root-session project plugin submitting content-free mailbox wake-ups as native prompts",
	EvidenceStatus: "source-verified (model-free; no live wake-up run)", EvidenceDate: "2026-10-11", NativeRoutes: []NativeRoute{
		{Route: QueueWakeRouteID, SuccessBoundary: "A normal wake-up is submitted as a queued prompt; OpenCode starts a turn when idle, otherwise after the current turn. Submission is not proof the agent read its inbox."},
		{Route: SteerWakeRouteID, SuccessBoundary: "A priority wake-up is submitted as a steering prompt; OpenCode starts a turn when idle, otherwise promotes it between steps. Steering is best effort and not proof the agent read its inbox."},
	},
}

func Evidence() ProfileEvidence {
	evidence := profileEvidence
	evidence.NativeRoutes = append([]NativeRoute(nil), profileEvidence.NativeRoutes...)
	return evidence
}
