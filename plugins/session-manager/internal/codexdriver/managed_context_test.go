package codexdriver

import (
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

func TestManagedBootstrapArmingDoesNotInvokeNative(t *testing.T) {
	control := successfulController()
	server := listenTestServer(t, newTestDriver(t, control))
	request := Request{Version: ProtocolVersion, MethodID: "codex/managed-context", BindingID: testBinding, NativeThreadID: testThread}
	if response := roundTrip(t, server.Path(), request); response.Outcome != "failed" || response.ManagedContext != nil {
		t.Fatalf("unarmed bootstrap: %+v", response)
	}
	value := teamup.ManagedContext{SessionHandle: "private-service-handle", SubjectNamespace: "codex", SubjectValue: testThread,
		Owner: teamup.ManagedContextOwner{ControlOwner: teamup.ControlOwner{ControlMode: "managed", ServiceID: "session-manager", EnablementRevision: 1, BindingID: testBinding, AcquisitionID: "acquisition-one", Revision: 1}, EffectAuthority: teamup.EffectAuthority{CommandID: "cmd_0123456789abcdefghjkmnpqrs", Epoch: 1}}}
	if err := server.SetManagedContext(value); err != nil {
		t.Fatal(err)
	}
	if response := roundTrip(t, server.Path(), request); response.Outcome != "succeeded" || response.ManagedContext == nil || *response.ManagedContext != value || response.ReceiptState != "" {
		t.Fatalf("armed bootstrap: %+v", response)
	}
	wrong := request
	wrong.BindingID = "another-binding"
	if response := roundTrip(t, server.Path(), wrong); response.Outcome != "failed" || response.ManagedContext != nil {
		t.Fatalf("wrong binding exposed context: %+v", response)
	}
	wrong = request
	wrong.NativeThreadID = testTurn
	if response := roundTrip(t, server.Path(), wrong); response.Outcome != "failed" || response.ManagedContext != nil {
		t.Fatalf("wrong native ID exposed context: %+v", response)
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
	if control.readCalls != 0 || control.steerCalls != 0 {
		t.Fatal("reading bootstrap context invoked native work")
	}
}
