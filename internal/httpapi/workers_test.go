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

type workerTemplatesConfig struct {
	ConfigService
	templates json.RawMessage
}

func (c workerTemplatesConfig) Document(context.Context, string) ConfigDocument {
	return ConfigDocument{Templates: c.templates}
}

func TestHTTPWorkerCreateUsesAppliedTemplates(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	_, directory := installHTTPWorkerHost(t, fixture)
	operator, _ := bootstrapOperator(t, fixture, true)
	body := `{"kind":"create","args":{"host":"` + directory.info.ServiceID + `","template":"claude","folder":"/fixture","model":"model","effort":null,"autocompact":"auto","display_name":"HTTP worker","description":""},"idempotency_key":"claude-template"}`
	fixture.server.config = workerTemplatesConfig{}
	response := fixture.request(http.MethodPost, "/v1/workers", body, operator, nil)
	if response.Code != 422 || !strings.Contains(response.Body.String(), `"code":"unknown_value"`) || !strings.Contains(response.Body.String(), `Unknown template: claude.`) {
		t.Fatalf("no applied templates: %d %s", response.Code, response.Body)
	}
	fixture.server.config = workerTemplatesConfig{templates: json.RawMessage(`{"claude":{"adapter":"claude-stream-json"}}`)}
	response = fixture.request(http.MethodPost, "/v1/workers", body, operator, nil)
	if response.Code != 201 {
		t.Fatalf("applied built-in template: %d %s", response.Code, response.Body)
	}
}

func createHTTPWorker(t *testing.T, fixture *apiFixture, operator, host string) chat.CreateWorkerResponse {
	t.Helper()
	fixture.server.config = workerFixtureConfig{}
	body := `{"kind":"create","args":{"host":"` + host + `","template":"worker","folder":"/fixture","model":"model","effort":null,"autocompact":"auto","display_name":"HTTP worker","description":""},"idempotency_key":"http-create"}`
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
		args := chat.CreateWorkerArgs{Autocompact: "auto", Host: directory.info.ServiceID, Template: "worker", Folder: "/fixture", Model: "model", DisplayName: name}
		rawArgs, _ := json.Marshal(args)
		body, _ := json.Marshal(chat.CreateWorkerRequest{Kind: "create", Args: rawArgs, IdempotencyKey: "invalid-name"})
		response := fixture.request(http.MethodPost, "/v1/workers", string(body), operator, nil)
		if response.Code != 422 || !strings.Contains(response.Body.String(), `"code":"input_invalid"`) || !strings.Contains(response.Body.String(), "Names must be 1–64 characters with no control characters.") {
			t.Fatalf("invalid name %q: %d %s", name, response.Code, response.Body)
		}
	}
	body := `{"kind":"create","args":{"host":"` + directory.info.ServiceID + `","template":"worker","folder":"/fixture","model":"model","effort":null,"autocompact":"auto","display_name":4,"description":""},"idempotency_key":"wrong-type"}`
	response := fixture.request(http.MethodPost, "/v1/workers", body, operator, nil)
	if response.Code != 400 {
		t.Fatalf("wrong name type: %d %s", response.Code, response.Body)
	}
}

func TestHTTPManagedDismissUsesRemoveAndReplacementDismissalWire(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	_, directory := installHTTPWorkerHost(t, fixture)
	operator, _ := bootstrapOperator(t, fixture, true)
	created := createHTTPWorker(t, fixture, operator, directory.info.ServiceID)
	body := `{"expected_revision":1,"confirm":true,"options":{"delete_native_session":true},"idempotency_key":"legacy-dismiss"}`
	path := "/v1/members/" + created.MemberID + ":dismiss"
	response := fixture.request(http.MethodPost, path, body, operator, nil)
	if response.Code != 200 {
		t.Fatalf("dismiss: %d %s", response.Code, response.Body)
	}
	assertContractSchema(t, "/components/schemas/DismissalResult", response.Body.Bytes())
	var result map[string]any
	decodeResponse(t, response, &result)
	if result["command_id"] == nil || result["cleanup"] != nil || result["replayed"] != false {
		t.Fatalf("dismiss: %s", response.Body)
	}
	record := fixture.request(http.MethodGet, "/v1/members/"+created.MemberID+"/dismissal", "", operator, nil)
	if record.Code != 200 {
		t.Fatalf("record: %d %s", record.Code, record.Body)
	}
	assertContractSchema(t, "/components/schemas/Dismissal", record.Body.Bytes())
	var document map[string]any
	decodeResponse(t, record, &document)
	if len(document) != 6 || document["command_id"] != result["command_id"] || document["kind"] != "remove" || document["delete_native_session"] != false {
		t.Fatalf("record: %s", record.Body)
	}
	retry := fixture.request(http.MethodPost, path, body, operator, nil)
	if retry.Code != 200 || retry.Body.String() != strings.Replace(response.Body.String(), `"replayed":false`, `"replayed":true`, 1) {
		t.Fatalf("retry: %d %s", retry.Code, retry.Body)
	}
	body = strings.Replace(body, `"legacy-dismiss"`, `"new-key"`, 1)
	refused := fixture.request(http.MethodPost, path, body, operator, nil)
	if refused.Code != 409 || !strings.Contains(refused.Body.String(), `"code":"member_removed"`) {
		t.Fatalf("removed: %d %s", refused.Code, refused.Body)
	}
}

func TestHTTPOpenWorkerCommandsContract(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	host, directory := installHTTPWorkerHost(t, fixture)
	operator, _ := bootstrapOperator(t, fixture, true)
	created := createHTTPWorker(t, fixture, operator, directory.info.ServiceID)
	response := fixture.request(http.MethodGet, "/v1/workers/open-commands", "", operator, nil)
	if response.Code != 200 || !strings.Contains(response.Body.String(), created.Command.CommandID) || !strings.Contains(response.Body.String(), `"member_name":"HTTP worker"`) {
		t.Fatalf("open: %d %s", response.Code, response.Body)
	}
	for query, message := range map[string]string{"?limit=0": "limit is invalid", "?limit=101": "limit is invalid", "?limit=abc": "limit is invalid", "?before=bad": "before is invalid", "?before=": "before is invalid", "?before=cmd_00000000000000000000000000": "before is invalid"} {
		for _, path := range []string{"/v1/workers/open-commands", "/v1/workers/" + created.MemberID + "/commands"} {
			response := fixture.request(http.MethodGet, path+query, "", operator, nil)
			if response.Code != 400 || !strings.Contains(response.Body.String(), `"code":"invalid_request"`) || !strings.Contains(response.Body.String(), message) {
				t.Fatalf("%s%s: %d %s", path, query, response.Code, response.Body)
			}
		}
	}
	agentResponse := fixture.joinAndBootstrap(`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"open-reader","display_name":"Reader"}`)
	if agentResponse.Code != 201 {
		t.Fatalf("agent: %d %s", agentResponse.Code, agentResponse.Body)
	}
	var agent struct {
		SessionHandle string `json:"session_handle"`
	}
	decodeResponse(t, agentResponse, &agent)
	for _, query := range []string{"", "?limit=0&before=bad", "?limit=1&limit=2", "?before=bad&before=bad"} {
		response := fixture.request(http.MethodGet, "/v1/workers/open-commands"+query, "", agent.SessionHandle, nil)
		if response.Code != 200 || !strings.Contains(response.Body.String(), `"items":[]`) || !strings.Contains(response.Body.String(), `"has_more":false`) {
			t.Fatalf("agent open: %d %s", response.Code, response.Body)
		}
	}
	response = fixture.request(http.MethodGet, "/v1/workers/"+created.MemberID+"/commands?limit=0", "", agent.SessionHandle, nil)
	if response.Code != 403 {
		t.Fatalf("agent history: %d %s", response.Code, response.Body)
	}
	response = fixture.request(http.MethodPost, "/v1/hosts/self/commands/"+created.Command.CommandID+":result", `{"outcome":"done","text":""}`, host, nil)
	if response.Code != 204 {
		t.Fatalf("finish: %d %s", response.Code, response.Body)
	}
	response = fixture.request(http.MethodGet, "/v1/workers/open-commands", "", operator, nil)
	if response.Code != 200 || strings.Contains(response.Body.String(), created.Command.CommandID) {
		t.Fatalf("closed: %d %s", response.Code, response.Body)
	}
}

func TestHTTPHostCandidatesRefreshAnswers(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	_, directory := installHTTPWorkerHost(t, fixture)
	operator, _ := bootstrapOperator(t, fixture, true)
	path := "/v1/hosts/" + directory.info.ServiceID + "/candidates:refresh"
	agentResponse := fixture.joinAndBootstrap(`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"refresher","display_name":"Refresher"}`)
	var agent struct {
		SessionHandle string `json:"session_handle"`
	}
	decodeResponse(t, agentResponse, &agent)
	response := fixture.request(http.MethodPost, path+"?x=1", `{"a":1}`, agent.SessionHandle, nil)
	if response.Code != 403 || !strings.Contains(response.Body.String(), "You can't control this worker.") {
		t.Fatalf("non-controller: %d %s", response.Code, response.Body)
	}
	for _, c := range []struct{ query, body, message string }{{"?x=1", "", "query is invalid"}, {"", `{}`, "body is invalid"}} {
		response = fixture.request(http.MethodPost, path+c.query, c.body, operator, nil)
		if response.Code != 400 || !strings.Contains(response.Body.String(), c.message) {
			t.Fatalf("%q %q: %d %s", c.query, c.body, response.Code, response.Body)
		}
	}
	response = fixture.request(http.MethodPost, path, "", operator, nil)
	if response.Code != 204 || response.Body.Len() != 0 {
		t.Fatalf("refresh: %d %s", response.Code, response.Body)
	}
	unknown := "svc_1111111111111111111111111b"
	response = fixture.request(http.MethodPost, "/v1/hosts/"+unknown+"/candidates:refresh", "", operator, nil)
	if response.Code != 409 || !strings.Contains(response.Body.String(), `"code":"host_not_connected"`) || !strings.Contains(response.Body.String(), "The host "+unknown+" isn't connected.") {
		t.Fatalf("unknown host: %d %s", response.Code, response.Body)
	}
	directory.connected = false
	response = fixture.request(http.MethodPost, path, "", operator, nil)
	if response.Code != 409 || !strings.Contains(response.Body.String(), "The host Fixture host isn't connected.") {
		t.Fatalf("disconnected: %d %s", response.Code, response.Body)
	}
}
