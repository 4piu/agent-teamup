package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
)

type workerFixtureConfig struct{ ConfigService }

func (workerFixtureConfig) Document(context.Context, string) ConfigDocument {
	return ConfigDocument{Templates: json.RawMessage(`{"worker":{"adapter":"claude-stream-json"}}`)}
}

func createHTTPWorker(t *testing.T, fixture *apiFixture, operator, host string) chat.CreateWorkerResponse {
	t.Helper()
	fixture.server.config = workerFixtureConfig{}
	body := `{"kind":"create","args":{"host":"` + host + `","template":"worker","folder":"/fixture","model":"model","effort":null,"display_name":"HTTP worker","description":""},"idempotency_key":"http-create"}`
	response := fixture.request(http.MethodPost, "/v1/workers", body, operator, nil)
	if response.Code != 201 {
		t.Fatalf("create: %d %s", response.Code, response.Body)
	}
	var created chat.CreateWorkerResponse
	decodeResponse(t, response, &created)
	return created
}

func TestHTTPWorkerCommandsRelayAndResultRoundTrip(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	host, directory := installHTTPWorkerHost(t, fixture)
	operator, _ := bootstrapOperator(t, fixture, true)
	created := createHTTPWorker(t, fixture, operator, directory.info.ServiceID)
	response := fixture.request(http.MethodGet, "/v1/hosts/self/commands?state=pending", "", host, nil)
	if response.Code != 200 || !strings.Contains(response.Body.String(), created.Command.CommandID) {
		t.Fatalf("dispatch: %d %s", response.Code, response.Body)
	}
	response = fixture.request(http.MethodPost, "/v1/hosts/self/commands/"+created.Command.CommandID+":result", `{"outcome":"done","text":""}`, host, nil)
	if response.Code != 204 {
		t.Fatalf("result: %d %s", response.Code, response.Body)
	}
	response = fixture.request(http.MethodPost, "/v1/workers/"+created.MemberID+"/commands", `{"kind":"pause","args":{},"idempotency_key":"pause"}`, operator, nil)
	if response.Code != 201 || !strings.Contains(response.Body.String(), `"state":"done"`) {
		t.Fatalf("pause: %d %s", response.Code, response.Body)
	}
	response = fixture.request(http.MethodGet, "/v1/workers/"+created.MemberID+"/commands?limit=1", "", operator, nil)
	var page chat.WorkerCommandPage
	decodeResponse(t, response, &page)
	if response.Code != 200 || len(page.Items) != 1 || !page.HasMore {
		t.Fatalf("page: %d %s", response.Code, response.Body)
	}
	response = fixture.request(http.MethodGet, "/v1/workers/"+created.MemberID+"/commands?limit=1&before="+page.Items[0].CommandID, "", operator, nil)
	decodeResponse(t, response, &page)
	if response.Code != 200 || len(page.Items) != 1 || page.HasMore {
		t.Fatalf("next page: %d %s", response.Code, response.Body)
	}
}

func TestHTTPWorkerCommandRoutesRejectWrongKindArgsAndQueries(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	host, directory := installHTTPWorkerHost(t, fixture)
	operator, _ := bootstrapOperator(t, fixture, true)
	created := createHTTPWorker(t, fixture, operator, directory.info.ServiceID)
	for _, body := range []string{
		`{"kind":"start","args":{"model":"model","effort":null},"idempotency_key":"bad"}`,
		`{"kind":"change_model","args":{},"idempotency_key":"bad"}`,
		`{"kind":"remove","args":{"conversation":"erase"},"idempotency_key":"bad"}`,
		`{"kind":"change_autocompact","args":{},"idempotency_key":"bad"}`,
	} {
		response := fixture.request(http.MethodPost, "/v1/workers/"+created.MemberID+"/commands", body, operator, nil)
		if response.Code != 400 || !strings.Contains(response.Body.String(), `"code":"invalid_request"`) || strings.Contains(response.Body.String(), `"details"`) {
			t.Fatalf("bad command %s: %d %s", body, response.Code, response.Body)
		}
	}
	for _, query := range []string{"", "?state=done", "?state=pending&state=pending", "?state=pending&other=1"} {
		response := fixture.request(http.MethodGet, "/v1/hosts/self/commands"+query, "", host, nil)
		if response.Code != 400 {
			t.Fatalf("bad pending query %s: %d %s", query, response.Code, response.Body)
		}
	}
	for _, query := range []string{"?limit=0", "?limit=101", "?limit=2&limit=3", "?before=bad", "?unknown=1"} {
		response := fixture.request(http.MethodGet, "/v1/workers/"+created.MemberID+"/commands"+query, "", operator, nil)
		if response.Code != 400 {
			t.Fatalf("bad history query %s: %d %s", query, response.Code, response.Body)
		}
	}
	response := fixture.request(http.MethodPost, "/v1/hosts/self/commands/"+created.Command.CommandID+":result", `{"outcome":"failed","text":""}`, host, nil)
	if response.Code != 400 {
		t.Fatalf("empty failure: %d %s", response.Code, response.Body)
	}
}

func TestHTTPWorkerNameValueRulesFollowShapeValidation(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	_, directory := installHTTPWorkerHost(t, fixture)
	operator, _ := bootstrapOperator(t, fixture, true)
	fixture.server.config = workerFixtureConfig{}
	for _, name := range []string{"", strings.Repeat("x", 65), "bad\nname"} {
		args := chat.CreateWorkerArgs{Host: directory.info.ServiceID, Template: "worker", Folder: "/fixture", Model: "model", DisplayName: name}
		rawArgs, _ := json.Marshal(args)
		body, _ := json.Marshal(chat.CreateWorkerRequest{Kind: "create", Args: rawArgs, IdempotencyKey: "invalid-name"})
		response := fixture.request(http.MethodPost, "/v1/workers", string(body), operator, nil)
		if response.Code != 422 || !strings.Contains(response.Body.String(), `"code":"input_invalid"`) || !strings.Contains(response.Body.String(), "Names must be 1–64 characters with no control characters.") {
			t.Fatalf("invalid name %q: %d %s", name, response.Code, response.Body)
		}
	}
	body := `{"kind":"create","args":{"host":"` + directory.info.ServiceID + `","template":"worker","folder":"/fixture","model":"model","effort":null,"display_name":4,"description":""},"idempotency_key":"wrong-type"}`
	response := fixture.request(http.MethodPost, "/v1/workers", body, operator, nil)
	if response.Code != 400 {
		t.Fatalf("wrong name type: %d %s", response.Code, response.Body)
	}
}
