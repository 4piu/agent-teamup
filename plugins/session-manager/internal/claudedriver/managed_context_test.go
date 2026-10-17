package claudedriver

import (
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

func TestManagedBootstrapArmingDoesNotSubmitInput(t *testing.T) {
	control := &fakeController{}
	server := listenTestServer(t, newTestDriver(t, control))
	request := Request{Version: ProtocolVersion, Method: "managed-context", BindingID: testBinding, NativeSessionID: testSession}
	if response := roundTrip(t, server.Path(), request); response.Outcome != "failed" || response.ManagedContext != nil {
		t.Fatalf("unarmed bootstrap: %+v", response)
	}
	value := teamup.ManagedContext{SessionHandle: "private-service-handle", SubjectNamespace: "claude", SubjectValue: testSession,
		Owner: teamup.ManagedContextOwner{ControlOwner: teamup.ControlOwner{ControlMode: "managed", ServiceID: "session-manager", EnablementRevision: 1, BindingID: testBinding, AcquisitionID: "acquisition-one", Revision: 1}, EffectAuthority: teamup.EffectAuthority{CommandID: "cmd_0123456789abcdefghjkmnpqrs", Epoch: 1}}}
	if err := server.SetManagedContext(value); err != nil {
		t.Fatal(err)
	}
	if response := roundTrip(t, server.Path(), request); response.Outcome != "succeeded" || response.ManagedContext == nil || *response.ManagedContext != value || response.ReceiptState != "" {
		t.Fatalf("armed bootstrap: %+v", response)
	}
	for _, mutate := range []func(*Request){
		func(r *Request) { r.BindingID = "another-binding" },
		func(r *Request) { r.NativeSessionID = "223e4567-e89b-12d3-a456-426614174000" },
		func(r *Request) { r.Text = "not a context query" },
	} {
		wrong := request
		mutate(&wrong)
		if response := roundTrip(t, server.Path(), wrong); response.Outcome != "failed" || response.ManagedContext != nil {
			t.Fatalf("mismatched bootstrap exposed context: %+v", response)
		}
	}
	changed := value
	changed.Owner.AcquisitionID = "acquisition-two"
	if err := server.SetManagedContext(changed); err == nil {
		t.Fatal("replaced the acquisition on an existing driver")
	}
	value.SessionHandle = "rotated-private-service-handle"
	if err := server.SetManagedContext(value); err != nil {
		t.Fatal(err)
	}
	if response := roundTrip(t, server.Path(), request); response.ManagedContext == nil || *response.ManagedContext != value {
		t.Fatalf("credential refresh: %+v", response)
	}
	control.mu.Lock()
	defer control.mu.Unlock()
	if control.calls != 0 {
		t.Fatal("reading bootstrap context submitted native input")
	}
}
