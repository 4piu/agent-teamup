package claude

import (
	"testing"
)

func TestEvidenceRecordsLandingProfile(t *testing.T) {
	evidence := Evidence()
	if evidence.Surface != "managed stream-JSON conversations (mail landed through the managed link) and project MCP BYOC conversations (mail landed by the connector)" || evidence.EvidenceStatus != "landing verified (P4a-2, P6-1)" || evidence.EvidenceDate != "2026-10-30" || len(evidence.NativeRoutes) != 0 {
		t.Fatalf("evidence=%+v", evidence)
	}
}
