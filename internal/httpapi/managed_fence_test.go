package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
)

func TestDeliveryFenceHTTPManagerStrictAndReplay(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	handle, auth := installHTTPBridgeFixture(t, fixture)
	if _, err := fixture.store.DB().Exec(`UPDATE plugin_enablements SET plugin_id = 'teamup.session-manager'
WHERE service_id = ?`, fixtureServiceID); err != nil {
		t.Fatal(err)
	}
	auth.pluginID = "teamup.session-manager"
	member, _, err := fixture.repo.FindOrCreateAgent(context.Background(),
		chat.AgentSubject{Namespace: "fixture/http", Value: "managed-fence"}, "Worker", "")
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/members/" + member.ID
	agent, _ := bootstrapTestAgent(t, fixture, "fence-denied-agent")
	if response := fixture.request(http.MethodPost, path+":fence-deliveries", `{"expected_revision":0,"operation_token":"pause-1"}`, agent, nil); response.Code != http.StatusForbidden {
		t.Fatalf("operator fence = %d %s", response.Code, response.Body.String())
	}
	if response := fixture.request(http.MethodPost, path+":fence-deliveries", `{"expected_revision":0,"operation_token":"pause-1","unknown":true}`, handle, nil); response.Code != http.StatusBadRequest {
		t.Fatalf("unknown field = %d %s", response.Code, response.Body.String())
	}
	if response := fixture.request(http.MethodPost, path+":fence-deliveries", `{"operation_token":"pause-1"}`, handle, nil); response.Code != http.StatusBadRequest {
		t.Fatalf("missing revision = %d %s", response.Code, response.Body.String())
	}
	response := fixture.request(http.MethodPost, path+":fence-deliveries", `{"expected_revision":0,"operation_token":"pause-1"}`, handle, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("fence = %d %s", response.Code, response.Body.String())
	}
	var result chat.ManagedFenceResult
	decodeResponse(t, response, &result)
	if result.Fence.State != "fenced" || result.Fence.Revision != 1 || result.Replayed {
		t.Fatalf("fence result = %#v", result)
	}
	response = fixture.request(http.MethodPost, path+":fence-deliveries", `{"expected_revision":0,"operation_token":"pause-1"}`, handle, nil)
	decodeResponse(t, response, &result)
	if response.Code != http.StatusOK || !result.Replayed {
		t.Fatalf("replay = %d %#v", response.Code, result)
	}
	response = fixture.request(http.MethodGet, path+"/delivery-fence", "", handle, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("inspect = %d %s", response.Code, response.Body.String())
	}
	response = fixture.request(http.MethodPost, path+":release-deliveries", `{"expected_revision":1,"operation_token":"pause-1"}`, handle, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("release = %d %s", response.Code, response.Body.String())
	}
	response = fixture.request(http.MethodPost, path+":fence-deliveries", `{"expected_revision":0,"operation_token":"pause-1"}`, handle, nil)
	if response.Code != http.StatusConflict {
		t.Fatalf("old pause = %d %s", response.Code, response.Body.String())
	}
	recoveryBody := `{"expected_revision":1,"operation_token":"pause-1","recovery_token":"recover-1"}`
	if response = fixture.request(http.MethodPost, path+":recover-deliveries", recoveryBody, agent, nil); response.Code != http.StatusForbidden {
		t.Fatalf("operator recovery = %d %s", response.Code, response.Body.String())
	}
	if response = fixture.request(http.MethodPost, path+":recover-deliveries", `{"expected_revision":1,"operation_token":"pause-1","recovery_token":"recover-1","extra":true}`, handle, nil); response.Code != http.StatusBadRequest {
		t.Fatalf("recovery unknown field = %d %s", response.Code, response.Body.String())
	}
	response = fixture.request(http.MethodPost, path+":recover-deliveries", recoveryBody, handle, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("recovery = %d %s", response.Code, response.Body.String())
	}
	decodeResponse(t, response, &result)
	if result.Fence.State != "fenced" || result.Fence.OperationToken != "recover-1" || result.Fence.Revision != 3 || result.Replayed {
		t.Fatalf("recovery result = %#v", result)
	}
	response = fixture.request(http.MethodPost, path+":recover-deliveries", recoveryBody, handle, nil)
	decodeResponse(t, response, &result)
	if response.Code != http.StatusOK || !result.Replayed {
		t.Fatalf("recovery replay = %d %#v", response.Code, result)
	}
	if _, err := fixture.store.DB().Exec(`UPDATE plugin_enablements SET enabled = 0, disabled_at_us = updated_at_us WHERE service_id = ?`, fixtureServiceID); err != nil {
		t.Fatal(err)
	}
	response = fixture.request(http.MethodGet, path+"/delivery-fence", "", handle, nil)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("disabled service = %d %s", response.Code, response.Body.String())
	}
}

// C-21: an agent session may read only its own member's delivery fence. Other members stay refused as before, and
// every mutation stays with the manager and the operator.
func TestDeliveryFenceReadIsAllowedForTheCallersOwnMemberOnly(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	own, ownID := bootstrapTestAgent(t, fixture, "fence-own-reader")
	_, otherID := bootstrapTestAgent(t, fixture, "fence-other-reader")
	response := fixture.request(http.MethodGet, "/v1/members/"+ownID+"/delivery-fence", "", own, nil)
	var result chat.ManagedFenceResult
	decodeResponse(t, response, &result)
	if response.Code != http.StatusOK || result.Fence.MemberID != ownID || result.Fence.State != "released" {
		t.Fatalf("own read = %d %s", response.Code, response.Body.String())
	}
	if response = fixture.request(http.MethodGet, "/v1/members/"+otherID+"/delivery-fence", "", own, nil); response.Code != http.StatusForbidden {
		t.Fatalf("another member's read = %d %s", response.Code, response.Body.String())
	}
	for _, action := range []string{":fence-deliveries", ":release-deliveries", ":recover-deliveries"} {
		body := `{"expected_revision":0,"operation_token":"pause-1"}`
		if action == ":recover-deliveries" {
			body = `{"expected_revision":1,"operation_token":"pause-1","recovery_token":"recover-1"}`
		}
		if response = fixture.request(http.MethodPost, "/v1/members/"+ownID+action, body, own, nil); response.Code != http.StatusForbidden {
			t.Fatalf("own %s = %d %s", action, response.Code, response.Body.String())
		}
	}
}
