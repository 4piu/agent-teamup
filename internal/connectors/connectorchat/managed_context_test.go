package connectorchat

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestManagedContextIsExplicitAndBoundToNativeIdentity(t *testing.T) {
	t.Setenv(ManagedContextEnvironment, "")
	if value, err := ManagedContextFromEnvironment("codex", "native-session-id"); err != nil || value != nil {
		t.Fatalf("BYOC unexpectedly needs managed context: %v %v", value, err)
	}
	value := ManagedContext{SessionHandle: "private-service-secret", SubjectNamespace: "codex", SubjectValue: "native-session-id",
		Owner: ManagedControlOwner{ControlMode: "managed", ServiceID: "session-manager", EnablementRevision: 1, BindingID: "binding-one", AcquisitionID: "acquisition-one", Revision: 1, EffectAuthority: EffectAuthority{CommandID: "cmd_fixture", Epoch: 1}}}
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(ManagedContextEnvironment, string(data))
	if got, err := ManagedContextFromEnvironment("codex", value.SubjectValue); err != nil || got == nil || *got != value {
		t.Fatalf("managed context: %+v %v", got, err)
	}
	for _, authority := range []EffectAuthority{{Epoch: 1}, {CommandID: "cmd_fixture"}} {
		invalid := value
		invalid.Owner.EffectAuthority = authority
		data, _ := json.Marshal(invalid)
		t.Setenv(ManagedContextEnvironment, string(data))
		if got, err := ManagedContextFromEnvironment("codex", value.SubjectValue); err == nil || got != nil {
			t.Fatalf("accepted invalid effect authority: %+v", authority)
		}
	}
	t.Setenv(ManagedContextEnvironment, string(data))
	for _, namespace := range []string{"claude", "codex-managed"} {
		if _, err := ManagedContextFromEnvironment(namespace, value.SubjectValue); err == nil {
			t.Fatal("accepted another harness namespace")
		}
	}
	if _, err := ManagedContextFromEnvironment("codex", "another-native-id"); err == nil {
		t.Fatal("accepted another native conversation")
	}
	t.Setenv(ManagedContextEnvironment, "not json")
	if got, err := ManagedContextFromEnvironment("codex", value.SubjectValue); err == nil || got != nil {
		t.Fatal("malformed managed launch became BYOC")
	}
	profile := Profile{AdapterID: "codex", AdapterVersion: "1", SubjectNamespace: "codex", DisplayPrefix: "Codex", Description: "Managed conversation"}
	body, err := BootstrapBodyWithManagedContext(profile, value.SubjectValue, &value)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), value.SessionHandle) || strings.Contains(string(body), "session_handle") {
		t.Fatal("service authority leaked into model-facing bootstrap data")
	}
	var request map[string]json.RawMessage
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatal(err)
	}
	var owner map[string]json.RawMessage
	if err := json.Unmarshal(request["managed_owner"], &owner); err != nil || len(owner) != 4 {
		t.Fatalf("owner tuple: %s %v", request["managed_owner"], err)
	}
}
