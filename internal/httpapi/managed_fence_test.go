package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
)

func TestManagedDeliveryFenceHTTPServiceOnlyStrictAndReplay(t *testing.T) {
	fixture := newAPIFixture(t, nil)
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
	path := "/v1/managed/members/" + member.ID
	operator, _ := bootstrapOperator(t, fixture, false)
	if response := fixture.request(http.MethodPost, path+":fence-deliveries", `{"expected_revision":0,"operation_token":"pause-1"}`, operator, nil); response.Code != http.StatusUnauthorized && response.Code != http.StatusForbidden {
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
	if response = fixture.request(http.MethodPost, path+":recover-deliveries", recoveryBody, operator, nil); response.Code != http.StatusUnauthorized && response.Code != http.StatusForbidden {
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
