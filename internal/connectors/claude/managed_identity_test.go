package claude

import "testing"

func TestManagedBootstrapIdentityIsSeparateFromBYOC(t *testing.T) {
	profile := managedBootstrapProfile()
	if profile.AdapterID != ManagedAdapterID || profile.AdapterVersion != ManagedAdapterVersion ||
		profile.SubjectNamespace != managedSubjectNamespace || profile.SubjectNamespace == SubjectNamespace || profile.AdapterID == AdapterID {
		t.Fatalf("managed bootstrap profile = %+v", profile)
	}
}
