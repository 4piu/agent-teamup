package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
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
	unregistered := f.request(http.MethodPost, "/v1/managed/control-owners:claim", string(encoded), handle, nil)
	if unregistered.Code != http.StatusConflict || !strings.Contains(unregistered.Body.String(), "binding_not_registered") {
		t.Fatalf("unregistered claim %d %s", unregistered.Code, unregistered.Body.String())
	}
	register := `{"mode":"new","binding_id":"binding-1","origin":"spawn","command_id":"cmd-1"}`
	registered := f.request(http.MethodPost, "/v1/managed/bindings:register", register, handle, nil)
	if registered.Code != http.StatusOK || registered.Body.String() != `{"binding_id":"binding-1","origin":"spawn","linked":false,"member_id":null,"member_epoch":null,"replayed":false}`+"\n" {
		t.Fatalf("register %d %q", registered.Code, registered.Body.String())
	}
	if replayed := f.request(http.MethodPost, "/v1/managed/bindings:register", register, handle, nil); replayed.Code != http.StatusOK || !strings.Contains(replayed.Body.String(), `"replayed":true`) {
		t.Fatalf("register replay %d %s", replayed.Code, replayed.Body.String())
	}
	if conflict := f.request(http.MethodPost, "/v1/managed/bindings:register", `{"mode":"new","binding_id":"binding-1","origin":"spawn","command_id":"cmd-2"}`, handle, nil); conflict.Code != http.StatusConflict || !strings.Contains(conflict.Body.String(), "idempotency_conflict") {
		t.Fatalf("register conflict %d %s", conflict.Code, conflict.Body.String())
	}
	if invalid := f.request(http.MethodPost, "/v1/managed/bindings:register", `{"mode":"new","binding_id":"binding-2","origin":"spawn","command_id":"cmd-3","subject":{"namespace":"codex","value":"x"}}`, handle, nil); invalid.Code != http.StatusBadRequest {
		t.Fatalf("spawn with subject %d %s", invalid.Code, invalid.Body.String())
	}
	response := f.request(http.MethodPost, "/v1/managed/control-owners:claim", string(encoded), handle, nil)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"member_epoch":1`) {
		t.Fatalf("claim %d %s", response.Code, response.Body.String())
	}
	// The claim linked the binding: a confirm that still names it unlinked conflicts.
	if stale := f.request(http.MethodPost, "/v1/managed/bindings:register", `{"mode":"confirm","binding_id":"binding-1","member_id":null}`, handle, nil); stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), "binding_conflict") {
		t.Fatalf("stale confirm %d %s", stale.Code, stale.Body.String())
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
