package copilot

import "testing"

func TestManagedBootstrapIdentityIsSeparateFromBYOC(t *testing.T) {
	profile := managedCopilotProfile()
	if profile.AdapterID != "copilot-acp" || profile.AdapterVersion != AdapterVersion ||
		profile.SubjectNamespace != SubjectNamespace || profile.AdapterID == AdapterID {
		t.Fatalf("managed bootstrap profile = %+v", profile)
	}
}
