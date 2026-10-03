package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
)

func TestManagedOwnerHTTPIndependentAttachmentAndExactRelease(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	handle, auth := installHTTPBridgeFixture(t, f)
	if _, err := f.store.DB().Exec("UPDATE plugin_enablements SET plugin_id='teamup.session-manager' WHERE service_id=?", fixtureServiceID); err != nil {
		t.Fatal(err)
	}
	auth.pluginID = "teamup.session-manager"
	claimBody := map[string]any{"subject_namespace": "codex", "subject_value": "native-owner-http", "display_name": "Owned", "binding_id": "binding-1", "acquisition_id": "acquire-1/1", "expected_revision": 0}
	encoded, _ := json.Marshal(claimBody)
	response := f.request(http.MethodPost, "/v1/managed/control-owners:claim", string(encoded), handle, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("claim %d %s", response.Code, response.Body.String())
	}
	var claim chat.ManagedControlResult
	decodeResponse(t, response, &claim)
	bootstrap := AgentBootstrapRequest{AdapterID: "codex-app-server", AdapterVersion: "1", SubjectNamespace: "codex", SubjectValue: "native-owner-http", DisplayName: "Owned"}
	encoded, _ = json.Marshal(bootstrap)
	if response = f.request(http.MethodPost, "/v1/sessions/agent", string(encoded), "", nil); response.Code != http.StatusConflict {
		t.Fatalf("BYOC while owner offline %d %s", response.Code, response.Body.String())
	}
	bootstrap.ManagedOwner = &ManagedBootstrapOwner{BindingID: "binding-1", AcquisitionID: "acquire-wrong", Revision: 1}
	encoded, _ = json.Marshal(bootstrap)
	if response = f.request(http.MethodPost, "/v1/sessions/agent", string(encoded), handle, nil); response.Code != http.StatusConflict {
		t.Fatalf("wrong owner %d %s", response.Code, response.Body.String())
	}
	bootstrap.ManagedOwner.AcquisitionID = "acquire-1/1"
	encoded, _ = json.Marshal(bootstrap)
	response = f.request(http.MethodPost, "/v1/sessions/agent", string(encoded), handle, nil)
	if response.Code != http.StatusCreated {
		t.Fatalf("managed attachment %d %s", response.Code, response.Body.String())
	}
	var attachment agentBootstrapResponse
	decodeResponse(t, response, &attachment)
	if attachment.Member.ID != claim.MemberID {
		t.Fatal("identity changed on managed attachment")
	}
	if response = f.request(http.MethodDelete, "/v1/session", "", attachment.SessionHandle, nil); response.Code != http.StatusNoContent {
		t.Fatalf("close %d %s", response.Code, response.Body.String())
	}
	bootstrap.ManagedOwner = nil
	encoded, _ = json.Marshal(bootstrap)
	if response = f.request(http.MethodPost, "/v1/sessions/agent", string(encoded), "", nil); response.Code != http.StatusConflict {
		t.Fatalf("MCP loss released writer %d %s", response.Code, response.Body.String())
	}
	release := map[string]any{"member_id": claim.MemberID, "service_id": claim.Owner.ServiceID, "enablement_revision": claim.Owner.EnablementRevision, "binding_id": claim.Owner.BindingID, "acquisition_id": claim.Owner.AcquisitionID, "revision": claim.Owner.Revision}
	encoded, _ = json.Marshal(release)
	for i := 0; i < 2; i++ {
		if response = f.request(http.MethodPost, "/v1/managed/control-owners:release", string(encoded), handle, nil); response.Code != http.StatusOK {
			t.Fatalf("release/replay %d %s", response.Code, response.Body.String())
		}
	}
	encoded, _ = json.Marshal(claimBody)
	if response = f.request(http.MethodPost, "/v1/managed/control-owners:claim", string(encoded), handle, nil); response.Code != http.StatusConflict {
		t.Fatalf("released claim revived %d %s", response.Code, response.Body.String())
	}
	claimBody["acquisition_id"] = "acquire-2/2"
	claimBody["expected_revision"] = 1
	encoded, _ = json.Marshal(claimBody)
	if response = f.request(http.MethodPost, "/v1/managed/control-owners:claim", string(encoded), handle, nil); response.Code != http.StatusOK {
		t.Fatalf("secondclaim %d %s", response.Code, response.Body.String())
	}
	encoded, _ = json.Marshal(release)
	if response = f.request(http.MethodPost, "/v1/managed/control-owners:release", string(encoded), handle, nil); response.Code != http.StatusConflict {
		t.Fatalf("old release cleared newer owner %d %s", response.Code, response.Body.String())
	}
}
