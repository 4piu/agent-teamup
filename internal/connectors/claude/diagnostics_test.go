package claude

import (
	"strings"
	"testing"
)

func TestEvidenceAdvertisesWakeRoutesWithoutLiveProof(t *testing.T) {
	evidence := Evidence()
	if evidence.AdapterID != AdapterID || evidence.AdapterVersion != AdapterVersion || evidence.SubjectNamespace != SubjectNamespace ||
		evidence.HarnessVersion != "2.1.288" || !strings.Contains(evidence.EvidenceStatus, "no live wake-up run") || len(evidence.NativeRoutes) != 3 ||
		!strings.Contains(evidence.Surface, "BYOC") || !strings.Contains(evidence.Surface, "pull-only") ||
		evidence.NativeRoutes[0].Route != QueueMethodID || evidence.NativeRoutes[0].SuccessBoundary != QueueSuccessBoundary ||
		evidence.NativeRoutes[1].Route != SessionMessageMethodID || evidence.NativeRoutes[1].SuccessBoundary != SessionMessageSuccessBoundary ||
		evidence.NativeRoutes[2].Route != CompatibilityMethodID || evidence.NativeRoutes[2].SuccessBoundary != CompatibilitySuccessBoundary {
		t.Fatalf("evidence=%+v", evidence)
	}
	evidence.NativeRoutes[0].Route = "changed"
	if Evidence().NativeRoutes[0].Route != QueueMethodID {
		t.Fatal("Evidence returned shared mutable method storage")
	}
}
