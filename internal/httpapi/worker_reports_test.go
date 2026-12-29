package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
)

type fixtureHostDirectory struct {
	info      plugins.HostInfo
	sessionID string
	connected bool
}

func (directory *fixtureHostDirectory) HostBySession(id string) (plugins.HostInfo, bool) {
	return directory.info, directory.connected && id == directory.sessionID && len(directory.info.Adapters) > 0
}
func (directory *fixtureHostDirectory) Host(id string) (plugins.HostInfo, bool) {
	return directory.info, id == directory.info.ServiceID && len(directory.info.Adapters) > 0
}
func (directory *fixtureHostDirectory) ConnectedHosts() []plugins.HostInfo {
	if directory.connected && len(directory.info.Adapters) > 0 {
		return []plugins.HostInfo{directory.info}
	}
	return []plugins.HostInfo{}
}

func installHTTPWorkerHost(t *testing.T, fixture *apiFixture) (string, *fixtureHostDirectory) {
	t.Helper()
	handle, auth := installHTTPBridgeFixture(t, fixture)
	service, err := auth.AuthenticateService(t.Context(), session.Credential(handle))
	if err != nil {
		t.Fatal(err)
	}
	directory := &fixtureHostDirectory{info: plugins.HostInfo{ServiceID: auth.serviceID, PluginID: auth.pluginID, DisplayName: "Fixture host",
		Adapters: []plugins.HostAdapter{{AdapterID: "claude-stream-json", AdapterVersion: "1.0.0", SubjectNamespace: "test-subject"}}},
		sessionID: service.Session.ID, connected: true}
	fixture.server.hostDirectory = directory
	return handle, directory
}

func TestHTTPHostReportsUseDirectoryAndCanonicalMemberWorker(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	host, directory := installHTTPWorkerHost(t, fixture)
	operator, _ := bootstrapOperator(t, fixture, true)
	list := fixture.request(http.MethodGet, "/v1/hosts", "", operator, nil)
	if list.Code != 200 || !strings.Contains(list.Body.String(), `"report":null`) {
		t.Fatalf("unreported host: %d %s", list.Code, list.Body)
	}
	if response := fixture.request(http.MethodPut, "/v1/hosts/self", `{"default_folder":"/fixture","adapters":[]}`, host, nil); response.Code != 204 {
		t.Fatalf("report: %d %s", response.Code, response.Body)
	}
	list = fixture.request(http.MethodGet, "/v1/hosts", "", operator, nil)
	if list.Code != 200 || !strings.Contains(list.Body.String(), `"report":{"default_folder":"/fixture","adapters":[]}`) {
		t.Fatalf("reported host: %d %s", list.Code, list.Body)
	}
	directory.connected = false
	list = fixture.request(http.MethodGet, "/v1/hosts", "", operator, nil)
	if list.Code != 200 || strings.TrimSpace(list.Body.String()) != `{"hosts":[]}` {
		t.Fatalf("disconnected host: %d %s", list.Code, list.Body)
	}
	directory.connected = true
	missing := "mem_00000000000000000000000000"
	body := `{"adapter":"claude-stream-json","app_process":{"pid":123,"started":"456"},"background_tasks":0,"state":"running","sub_state":"idle","reason":null,"model":null,"effort":null,"context":null,"autocompact":null,"limits":[],"resumes_at":null,"reason_detail":null,"recovering_since":null}`
	response := fixture.request(http.MethodPut, "/v1/hosts/self/workers/"+missing, body, host, nil)
	if response.Code != 404 || strings.TrimSpace(response.Body.String()) != `{"error":{"code":"not_found","message":"No such worker."}}` {
		t.Fatalf("missing member: %d %s", response.Code, response.Body)
	}
	joined, err := fixture.repo.EnrollAgent(t.Context(), chat.JoinRequest{
		Subject:     chat.AgentSubject{Namespace: "test-subject", Value: "worker-one"},
		DisplayName: "Worker one", AdapterID: "fixture.byoc", AdapterVersion: "1", IdempotencyKey: "worker-one",
	})
	if err != nil {
		t.Fatal(err)
	}
	body = strings.Replace(body, `"reason":null`, `"reason":"Codex's last turn failed."`, 1)
	body = strings.Replace(body, `"reason_detail":null`, `"reason_detail":"first line\nsecond line"`, 1)
	response = fixture.request(http.MethodPut, "/v1/hosts/self/workers/"+joined.Member.ID, body, host, nil)
	if response.Code != 204 {
		t.Fatalf("worker report: %d %s", response.Code, response.Body)
	}
	response = fixture.request(http.MethodGet, "/v1/members/"+joined.Member.ID, "", operator, nil)
	var member struct {
		Worker *chat.Worker `json:"worker"`
	}
	decodeResponse(t, response, &member)
	if response.Code != 200 || member.Worker == nil || member.Worker.State != "running" || member.Worker.HostID != directory.info.ServiceID {
		t.Fatalf("worker projection: %d %s", response.Code, response.Body)
	}
	if member.Worker.ReasonDetail == nil || *member.Worker.ReasonDetail != "first line\nsecond line" {
		t.Fatalf("worker projection lost failure detail: %s", response.Body)
	}
	raw, err := json.Marshal(member.Worker)
	if err != nil {
		t.Fatal(err)
	}
	assertContractSchema(t, "/components/schemas/Worker", raw)
	if strings.Contains(response.Body.String(), `"app_process"`) {
		t.Fatal("member projection exposes the worker process")
	}
	processes, err := fixture.repo.ManagedProcesses(t.Context())
	if err != nil || len(processes) != 0 {
		t.Fatalf("person-run process included: %+v, %v", processes, err)
	}

}

func TestHTTPNonHostRefusedBeforeBodyOnEverySelfRoute(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, directory := installHTTPWorkerHost(t, fixture)
	directory.info.Adapters = nil
	for _, route := range []struct{ method, path string }{
		{http.MethodPut, "/v1/hosts/self"},
		{http.MethodPut, "/v1/hosts/self/workers/mem_00000000000000000000000000"},
		{http.MethodGet, "/v1/hosts/self/commands?state=pending"},
		{http.MethodPost, "/v1/hosts/self/commands/cmd_00000000000000000000000000:result"},
	} {
		response := fixture.request(route.method, route.path, `{"unexpected":true}`, handle, nil)
		if response.Code != 403 || strings.TrimSpace(response.Body.String()) != `{"error":{"code":"not_a_host","message":"Only a worker host can send this."}}` {
			t.Fatalf("%s: %d %s", route.path, response.Code, response.Body)
		}
	}
}

func TestHTTPWorkerReportSchemaRejectsMalformedNestedFields(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, _ := installHTTPWorkerHost(t, fixture)
	base := `{"adapter":"claude-stream-json","app_process":null,"background_tasks":0,"state":"running","sub_state":"idle","reason":null,"model":null,"effort":null,"context":null,"autocompact":null,"limits":[],"resumes_at":null,"reason_detail":null,"recovering_since":null}`
	for _, mutation := range []struct {
		field  string
		value  any
		remove bool
	}{
		{"state", "invented", false}, {"limits", nil, false}, {"limits", []any{map[string]any{"account": "a", "figure": "f"}}, false},
		{"context", map[string]any{"used_tokens": 0}, false}, {"context", map[string]any{"used_tokens": -1, "window_tokens": nil}, false},
		{"context", map[string]any{"used_tokens": 0, "window_tokens": 0}, false}, {"reason", strings.Repeat("x", 1025), false},
		{"reason_detail", nil, true}, {"reason_detail", "", false}, {"reason_detail", strings.Repeat("界", 2001), false},
		{"recovering_since", "yesterday", false}, {"effort", nil, true}, {"rebind", nil, false},
		{"limits", []any{map[string]any{"account": "a", "figure": "f", "as_of": "not-a-time"}}, false},
		{"sub_state", nil, false},
		{"app_process", nil, true}, {"app_process", map[string]any{"pid": 0, "started": "456"}, false}, {"app_process", map[string]any{"pid": 123, "started": 456}, false},
		{"background_tasks", nil, true}, {"background_tasks", -1, false}, {"background_tasks", 10001, false}, {"background_tasks", 1.5, false}, {"background_tasks", "2", false},
	} {
		t.Run(fmt.Sprintf("%s-%v-%v", mutation.field, mutation.value, mutation.remove), func(t *testing.T) {
			var document map[string]any
			_ = json.Unmarshal([]byte(base), &document)
			if mutation.remove {
				delete(document, mutation.field)
			} else {
				document[mutation.field] = mutation.value
			}
			body, _ := json.Marshal(document)
			response := fixture.request(http.MethodPut, "/v1/hosts/self/workers/mem_00000000000000000000000000", string(body), handle, nil)
			if response.Code != 400 || !strings.Contains(response.Body.String(), `"code":"invalid_request"`) {
				t.Fatalf("%s: %d %s", body, response.Code, response.Body)
			}
		})
	}
}

func TestHTTPCapabilityReportValidatesShapeWithoutAppCatalog(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, _ := installHTTPWorkerHost(t, fixture)
	valid := `{"default_folder":"/fixture","adapters":[{"adapter":"claude-stream-json","available":true,"models":[{"model":"unlisted-model","efforts":["custom"]}],"default_model":null,"default_effort":null,"remove_options":["keep"],"capabilities":{"compact":false,"stop_task":false,"change_model":true},"candidates":[{"conversation":"conv","title":"Title","folder":"/remote"}]}]}`
	if response := fixture.request(http.MethodPut, "/v1/hosts/self", valid, handle, nil); response.Code != 204 {
		t.Fatalf("shape-valid report: %d %s", response.Code, response.Body)
	}
	for _, body := range []string{`{}`, `{"default_folder":"/fixture","adapters":null}`, strings.Replace(valid, `"efforts":["custom"]`, `"efforts":null`, 1), strings.Replace(valid, `"remove_options":["keep"]`, `"remove_options":[]`, 1), strings.Replace(valid, `"folder":"/remote"`, `"folder":null`, 1), strings.Replace(valid, `"default_effort":null,`, ``, 1)} {
		response := fixture.request(http.MethodPut, "/v1/hosts/self", body, handle, nil)
		if response.Code != 400 {
			t.Fatalf("invalid report %s: %d %s", body, response.Code, response.Body)
		}
	}
}

func TestHTTPWorkerReportBackgroundTasksMustBeZeroUnlessRunning(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, _ := installHTTPWorkerHost(t, fixture)
	for _, tc := range []struct {
		state, sub string
		count      int
		want       int
	}{
		{"stopped", "null", 3, 400}, {"needs_you", "null", 1, 400}, {"limited", "null", 1, 400},
		{"running", `"idle"`, 3, 404}, // past the schema: the member doesn't exist
	} {
		resumes := "null"
		if tc.state == "limited" {
			resumes = `"2030-01-01T00:00:00Z"`
		}
		body := fmt.Sprintf(`{"adapter":"claude-stream-json","app_process":null,"background_tasks":%d,"state":%q,"sub_state":%s,"reason":null,"model":null,"effort":null,"context":null,"autocompact":null,"limits":[],"resumes_at":%s,"reason_detail":null,"recovering_since":null}`, tc.count, tc.state, tc.sub, resumes)
		response := fixture.request(http.MethodPut, "/v1/hosts/self/workers/mem_00000000000000000000000000", body, handle, nil)
		if response.Code != tc.want {
			t.Fatalf("%s with %d tasks: %d %s, want %d", tc.state, tc.count, response.Code, response.Body, tc.want)
		}
	}
}
