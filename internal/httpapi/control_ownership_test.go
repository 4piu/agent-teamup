package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/identity"
)

func seedHTTPEffectCommand(t *testing.T, f *apiFixture, operation string, digit byte) chat.EffectAuthority {
	t.Helper()
	id, err := identity.Generate("cmd")
	if err != nil {
		t.Fatal(err)
	}
	var sessionID string
	if err := f.store.DB().QueryRow(`SELECT session_id FROM plugin_service_current_sessions WHERE service_id=?`, fixtureServiceID).Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMicro()
	if _, err := f.store.DB().Exec(`INSERT INTO plugin_service_commands(command_id,service_id,service_session_id,operation_id,operation_version,operation_destructive,arguments_json,result_schema_json,requester_role,requester_scope,idempotency_key,request_digest_sha256,state,revision,created_at_us,updated_at_us,dispatched_at_us) VALUES(?,?,?,?,1,1,'{}','{}','operator','operator',?,?,'dispatched',2,?,?,?)`, id, fixtureServiceID, sessionID, operation, id+string(digit), make([]byte, 32), now, now, now); err != nil {
		t.Fatal(err)
	}
	return chat.EffectAuthority{CommandID: id, Epoch: 1}
}

func TestManagedOwnerHTTPIndependentAttachmentAndExactRelease(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	handle, auth := installHTTPBridgeFixture(t, f)
	if _, err := f.store.DB().Exec("UPDATE plugin_enablements SET plugin_id='teamup.session-manager' WHERE service_id=?", fixtureServiceID); err != nil {
		t.Fatal(err)
	}
	auth.pluginID = "teamup.session-manager"
	authority := seedHTTPEffectCommand(t, f, "worker.spawn", '1')
	claimBody := map[string]any{"subject_namespace": "codex", "subject_value": "native-owner-http", "display_name": "Owned", "binding_id": "binding-1", "acquisition_id": "acquire-1/1", "expected_revision": 0, "effect_authority": authority}
	encoded, _ := json.Marshal(claimBody)
	unregistered := f.request(http.MethodPost, "/v1/managed/control-owners:claim", string(encoded), handle, nil)
	if unregistered.Code != http.StatusConflict || !strings.Contains(unregistered.Body.String(), "binding_not_registered") {
		t.Fatalf("unregistered claim %d %s", unregistered.Code, unregistered.Body.String())
	}
	registerBytes, _ := json.Marshal(map[string]any{"mode": "new", "binding_id": "binding-1", "origin": "spawn", "command_id": authority.CommandID, "effect_authority": authority})
	register := string(registerBytes)
	registered := f.request(http.MethodPost, "/v1/managed/bindings:register", register, handle, nil)
	if registered.Code != http.StatusOK || registered.Body.String() != `{"binding_id":"binding-1","origin":"spawn","linked":false,"member_id":null,"member_epoch":null,"replayed":false}`+"\n" {
		t.Fatalf("register %d %q", registered.Code, registered.Body.String())
	}
	if replayed := f.request(http.MethodPost, "/v1/managed/bindings:register", register, handle, nil); replayed.Code != http.StatusOK || !strings.Contains(replayed.Body.String(), `"replayed":true`) {
		t.Fatalf("register replay %d %s", replayed.Code, replayed.Body.String())
	}
	other := seedHTTPEffectCommand(t, f, "worker.spawn", '2')
	otherBytes, _ := json.Marshal(map[string]any{"mode": "new", "binding_id": "binding-1", "origin": "spawn", "command_id": other.CommandID, "effect_authority": other})
	if conflict := f.request(http.MethodPost, "/v1/managed/bindings:register", string(otherBytes), handle, nil); conflict.Code != http.StatusConflict || !strings.Contains(conflict.Body.String(), "idempotency_conflict") {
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
	confirmBytes, _ := json.Marshal(map[string]any{"mode": "confirm", "binding_id": "binding-1", "member_id": nil, "effect_authority": authority})
	if stale := f.request(http.MethodPost, "/v1/managed/bindings:register", string(confirmBytes), handle, nil); stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), "binding_conflict") {
		t.Fatalf("stale confirm %d %s", stale.Code, stale.Body.String())
	}
	var claim chat.ManagedControlResult
	decodeResponse(t, response, &claim)
	bootstrap := AgentBootstrapRequest{AdapterID: "codex-app-server", AdapterVersion: "1", SubjectNamespace: "codex", SubjectValue: "native-owner-http", DisplayName: "Owned"}
	encoded, _ = json.Marshal(bootstrap)
	if response = f.request(http.MethodPost, "/v1/sessions/agent", string(encoded), "", nil); response.Code != http.StatusConflict {
		t.Fatalf("BYOC while owner offline %d %s", response.Code, response.Body.String())
	}
	bootstrap.ManagedOwner = &ManagedBootstrapOwner{BindingID: "binding-1", AcquisitionID: "acquire-wrong", Revision: 1, EffectAuthority: authority}
	encoded, _ = json.Marshal(bootstrap)
	if response = f.request(http.MethodPost, "/v1/sessions/agent", string(encoded), handle, nil); response.Code != http.StatusConflict {
		t.Fatalf("wrong owner %d %s", response.Code, response.Body.String())
	}
	bootstrap.ManagedOwner = &ManagedBootstrapOwner{BindingID: "binding-1", AcquisitionID: "acquire-1/1", Revision: 1}
	encoded, _ = json.Marshal(bootstrap)
	if response = f.request(http.MethodPost, "/v1/sessions/agent", string(encoded), handle, nil); response.Code != http.StatusConflict {
		t.Fatalf("authority-bearing owner omission %d %s", response.Code, response.Body.String())
	}
	bootstrap.ManagedOwner.EffectAuthority = authority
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

func TestLegacyManagedOwnerMayAttachWithoutEffectAuthority(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	handle, auth := installHTTPBridgeFixture(t, f)
	auth.pluginID = "teamup.session-manager"
	if _, err := f.store.DB().Exec("UPDATE plugin_enablements SET plugin_id='teamup.session-manager' WHERE service_id=?", fixtureServiceID); err != nil {
		t.Fatal(err)
	}
	subject := chat.AgentSubject{Namespace: "codex", Value: "legacy-owner-http"}
	member, _, err := f.repo.FindOrCreateAgent(context.Background(), subject, "Legacy", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.DB().Exec(`INSERT INTO worker_bindings(binding_id,service_id,origin,member_id,member_epoch,registered_at_us,linked_at_us,linked_at_registration) VALUES('legacy-binding',?,'legacy',?,1,1,1,1)`, fixtureServiceID, member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.DB().Exec(`INSERT INTO agent_control_owners(member_id,control_mode,owner_service_id,owner_enablement_revision,owner_binding_id,owner_acquisition_id,ownership_revision) VALUES(?,'managed',?,1,'legacy-binding','legacy-acquisition',1)`, member.ID, fixtureServiceID); err != nil {
		t.Fatal(err)
	}
	body := AgentBootstrapRequest{AdapterID: "codex-app-server", AdapterVersion: "1", SubjectNamespace: subject.Namespace, SubjectValue: subject.Value, DisplayName: "Legacy", ManagedOwner: &ManagedBootstrapOwner{BindingID: "legacy-binding", AcquisitionID: "legacy-acquisition", Revision: 1}}
	encoded, _ := json.Marshal(body)
	response := f.request(http.MethodPost, "/v1/sessions/agent", string(encoded), handle, nil)
	if response.Code != http.StatusCreated {
		t.Fatalf("legacy attach %d %s", response.Code, response.Body.String())
	}
}
