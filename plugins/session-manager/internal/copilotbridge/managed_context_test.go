package copilotbridge

import (
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"testing"
)

func fixtureManagedContext(namespace string) teamup.ManagedContext {
	return teamup.ManagedContext{SessionHandle: "fixture-service-authority", SubjectNamespace: namespace, SubjectValue: bridgeSessionID, Owner: teamup.ManagedContextOwner{ControlOwner: teamup.ControlOwner{ControlMode: "managed", ServiceID: "svc_fixture", EnablementRevision: 1, BindingID: "bnd_fixture", AcquisitionID: "acquire-fixture/1", Revision: 1}, EffectAuthority: teamup.EffectAuthority{CommandID: "cmd_0123456789abcdefghjkmnpqrs", Epoch: 1}}}
}

func TestBridgeRefusesUnarmedManagedAttachment(t *testing.T) {
	bridge := &Bridge{}
	if err := bridge.Bind(bridgeSessionID, &fixturePromptController{sessionID: bridgeSessionID}); err == nil {
		t.Fatal("unarmed managed process could bootstrap as BYOC")
	}
}
