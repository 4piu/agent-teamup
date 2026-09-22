package claude

import (
	"strings"
	"testing"
)

func TestEvidenceAdvertisesProvenManagedAndBYOCSurfaces(t *testing.T) {
	evidence := Evidence()
	if evidence.AdapterID != AdapterID || evidence.AdapterVersion != AdapterVersion || evidence.SubjectNamespace != SubjectNamespace ||
		evidence.HarnessVersion != "2.1.278" || evidence.EvidenceStatus != "passing" || len(evidence.Methods) != 3 ||
		!strings.Contains(evidence.Surface, "BYOC") || !strings.Contains(evidence.Surface, "pull-only") ||
		evidence.Methods[0].MethodID != QueueMethodID || evidence.Methods[0].ContractVersion != 1 || evidence.Methods[0].SuccessBoundary != QueueSuccessBoundary ||
		evidence.Methods[1].MethodID != SessionMessageMethodID || evidence.Methods[1].ContractVersion != 1 || evidence.Methods[1].SuccessBoundary != SessionMessageSuccessBoundary ||
		evidence.Methods[2].MethodID != CompatibilityMethodID || evidence.Methods[2].ContractVersion != 1 || evidence.Methods[2].SuccessBoundary != CompatibilitySuccessBoundary {
		t.Fatalf("evidence=%+v", evidence)
	}
	evidence.Methods[0].MethodID = "changed"
	if Evidence().Methods[0].MethodID != QueueMethodID {
		t.Fatal("Evidence returned shared mutable method storage")
	}
}
