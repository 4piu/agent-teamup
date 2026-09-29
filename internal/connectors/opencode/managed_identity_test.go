package opencode

import "testing"

func TestManagedBootstrapIdentityIsSeparateFromBYOC(t *testing.T) {
	profile := managedBootstrapProfile()
	if profile.AdapterID != "opencode-service" || profile.AdapterVersion != AdapterVersion ||
		profile.SubjectNamespace != SubjectNamespace || profile.AdapterID == AdapterID {
		t.Fatalf("managed bootstrap profile = %+v", profile)
	}
}
