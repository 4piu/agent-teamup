//go:build linux

package conformance

import (
	"testing"
	"time"
)

// Shared activity polling remains after removal of the obsolete busy-urgent
// steering case (Alice, msg_pnhxxwq7m3w7r7wjqwwbhn7cng; P6-2a K-2).
func waitOnlineAgentStatus(t *testing.T, harness *conformanceHarness, project, wantedStatus string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		snapshot := decodeObject(t, harness.run(t, project, "chat", "snapshot", "--json"))
		members, _ := snapshot["members"].([]any)
		for _, rawMember := range members {
			member, _ := rawMember.(map[string]any)
			activity, _ := member["activity"].(map[string]any)
			if member["kind"] != "agent" || member["presence"] != "online" || activity == nil ||
				activity["historical"] != false || activity["status"] != wantedStatus {
				continue
			}
			memberID, _ := member["id"].(string)
			if memberID != "" {
				return memberID
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no agent reported native status %s", wantedStatus)
	return ""
}
