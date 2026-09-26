package copilot

import "testing"

func TestManagedBootstrapIdentityIsSeparateFromBYOC(t *testing.T) {
	profile := managedBootstrapProfile()
	if profile.AdapterID != "copilot-acp" || profile.AdapterVersion != "1.0.86" ||
		profile.SubjectNamespace != SubjectNamespace || profile.AdapterID == AdapterID {
		t.Fatalf("managed bootstrap profile = %+v", profile)
	}
}
