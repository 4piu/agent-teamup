package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/activity"
	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
)

func installCleanupHTTPFixture(t *testing.T, f *apiFixture) (string, *fixtureServiceAuthentication) {
	t.Helper()
	handle, auth := installHTTPBridgeFixture(t, f)
	auth.pluginID = "teamup.session-manager"
	if _, err := f.store.DB().Exec("UPDATE plugin_enablements SET plugin_id=? WHERE service_id=?", auth.pluginID, fixtureServiceID); err != nil {
		t.Fatal(err)
	}
	return handle, auth
}

func cleanupHTTPControl(t *testing.T, f *apiFixture, handle string) (chat.ServiceControl, chat.ManagedControlResult) {
	t.Helper()
	authority := seedHTTPEffectCommand(t, f, "worker.spawn", '3')
	registration, _ := json.Marshal(map[string]any{"mode": "new", "binding_id": "binding:cleanup", "origin": "spawn", "command_id": authority.CommandID, "effect_authority": authority})
	response := f.request(http.MethodPost, "/v1/managed/bindings:register", string(registration), handle, nil)
	if response.Code != 200 {
		t.Fatalf("register: %d %s", response.Code, response.Body)
	}
	claimBody, _ := json.Marshal(map[string]any{"subject_namespace": "codex", "subject_value": "native-cleanup", "display_name": "Cleanup", "binding_id": "binding:cleanup", "acquisition_id": "acq-cleanup", "expected_revision": 0, "effect_authority": authority})
	response = f.request(http.MethodPost, "/v1/managed/control-owners:claim", string(claimBody), handle, nil)
	if response.Code != 200 {
		t.Fatalf("claim: %d %s", response.Code, response.Body)
	}
	var claim chat.ManagedControlResult
	decodeResponse(t, response, &claim)
	operator, _ := bootstrapOperator(t, f, true)
	member, err := f.repo.GetMember(context.Background(), claim.MemberID)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"expected_revision": member.Revision, "confirm": true, "options": map[string]bool{"delete_native_session": false}, "idempotency_key": "cleanup-dismiss"})
	refused := f.request(http.MethodPost, "/v1/members/"+claim.MemberID+":dismiss", strings.Replace(string(body), `"delete_native_session":false`, `"delete_native_session":true`, 1), operator, nil)
	if refused.Code != 400 || errorCode(t, refused) != "native_deletion_unsupported" {
		t.Fatalf("new native deletion: %d %s", refused.Code, refused.Body)
	}
	assertContractSchema(t, "/components/schemas/Error", refused.Body.Bytes())
	response = f.request(http.MethodPost, "/v1/members/"+claim.MemberID+":dismiss", string(body), operator, nil)
	if response.Code != 200 {
		t.Fatalf("dismiss: %d %s", response.Code, response.Body)
	}
	assertContractSchema(t, "/components/schemas/DismissalResult", response.Body.Bytes())
	response = f.request(http.MethodGet, "/v1/service-controls", "", handle, nil)
	if response.Code != 200 {
		t.Fatalf("controls: %d %s", response.Code, response.Body)
	}
	assertContractSchema(t, "/components/schemas/ServiceControlPage", response.Body.Bytes())
	var page chat.ServiceControlPage
	decodeResponse(t, response, &page)
	if len(page.Controls) != 1 || page.NextAfter != nil {
		t.Fatalf("page: %+v", page)
	}
	return page.Controls[0], claim
}

func TestCleanupHTTPContractAndFinalReplay(t *testing.T) {
	f := newAPIFixture(t, nil)
	handle, _ := installCleanupHTTPFixture(t, f)
	control, _ := cleanupHTTPControl(t, f, handle)
	consume := "/v1/service-controls/" + control.ControlID + ":consume"
	consumeBody := `{"obligation_id":"obligation-1","obligation_revision":1,"hold_id":"ctl:` + control.ControlID + `"}`
	report := "/v1/service-controls/" + control.ControlID + ":report-result"
	check := func(response *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if response.Code != status || (code != "" && errorCode(t, response) != code) {
			t.Fatalf("response: %d %s", response.Code, response.Body)
		}
		if response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("cleanup response is cacheable")
		}
	}
	check(f.request(http.MethodPost, consume, consumeBody, handle, nil), 409, "cleanup_hold_required")
	if _, err := f.store.DB().Exec("INSERT INTO service_work_holds(service_id,hold_id,created_at_us) VALUES(?,?,1)", fixtureServiceID, "ctl:"+control.ControlID); err != nil {
		t.Fatal(err)
	}
	response := f.request(http.MethodPost, consume, consumeBody, handle, nil)
	check(response, 200, "")
	assertContractSchema(t, "/components/schemas/ServiceControlConsumed", response.Body.Bytes())
	var consumed chat.ServiceControlConsumed
	decodeResponse(t, response, &consumed)
	body := `{"report_key":"rk-http","revision":1,"kind":"dismissal","outcome":"cleaned","links":[{"resource":"native_session","resource_id":"res_native","action":"retain","disposition":"satisfied","item_state":"retained","subject":{"namespace":"codex","value":"native-cleanup"}}]}`
	check(f.request(http.MethodPost, report, body, handle, nil), 409, "binding_not_retired")
	response = f.request(http.MethodPost, "/v1/service-bindings/binding:cleanup:retire", "", handle, nil)
	check(response, 200, "")
	assertContractSchema(t, "/components/schemas/BindingRetirementResult", response.Body.Bytes())
	if !strings.Contains(response.Body.String(), `"member_id":"`) {
		t.Fatal("linked retirement lost member")
	}
	response = f.request(http.MethodPost, report, body, handle, nil)
	check(response, 200, "")
	assertContractSchema(t, "/components/schemas/ControlCleanupReported", response.Body.Bytes())
	if _, err := f.store.DB().Exec("UPDATE service_work_holds SET released_at_us=2 WHERE hold_id=?", "ctl:"+control.ControlID); err != nil {
		t.Fatal(err)
	}
	response = f.request(http.MethodPost, consume, consumeBody, handle, nil)
	check(response, 200, "")
	var replay chat.ServiceControlConsumed
	decodeResponse(t, response, &replay)
	if !replay.Replayed || !replay.ConsumedAt.Equal(consumed.ConsumedAt) {
		t.Fatalf("consume replay: %+v", replay)
	}
	response = f.request(http.MethodPost, report, body, handle, nil)
	check(response, 200, "")
	if !strings.Contains(response.Body.String(), `"replayed":true`) {
		t.Fatal("report not replayed")
	}
	operator, _ := bootstrapOperator(t, f, true)
	response = f.request(http.MethodGet, "/v1/members/"+control.MemberID+"/dismissal", "", operator, nil)
	if response.Code != 200 {
		t.Fatalf("dismissal view: %d %s", response.Code, response.Body)
	}
	assertContractSchema(t, "/components/schemas/Dismissal", response.Body.Bytes())
	if !strings.Contains(response.Body.String(), `"state":"proved"`) {
		t.Fatalf("current cleanup: %s", response.Body)
	}
	member, err := f.repo.GetMember(context.Background(), control.MemberID)
	if err != nil {
		t.Fatal(err)
	}
	newRequest, _ := json.Marshal(map[string]any{"expected_revision": member.Revision, "confirm": true, "options": map[string]bool{"delete_native_session": false}, "idempotency_key": "after-cleanup"})
	response = f.request(http.MethodPost, "/v1/members/"+control.MemberID+":dismiss", string(newRequest), operator, nil)
	if response.Code != 200 {
		t.Fatalf("new key after cleanup: %d %s", response.Code, response.Body)
	}
	assertContractSchema(t, "/components/schemas/DismissalResult", response.Body.Bytes())
	other := strings.Replace(strings.Replace(strings.Replace(body, `rk-http`, `rk-http-2`, 1), `"retained"`, `"archived"`, 1), `"action":"retain"`, `"action":"archive"`, 1)
	response = f.request(http.MethodPost, report, other, handle, nil)
	check(response, 409, "resource_conflict")
	if !strings.Contains(response.Body.String(), `"application":"conflict_recorded"`) || !strings.Contains(response.Body.String(), `"report_key":"rk-http-2"`) {
		t.Fatalf("conflict body: %s", response.Body)
	}
	check(f.request(http.MethodPost, report, strings.Replace(other, `rk-http-2`, `rk-http`, 1), handle, nil), 409, "idempotency_conflict")
	var conflicts int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM service_control_report_conflicts").Scan(&conflicts); err != nil || conflicts != 1 {
		t.Fatalf("durable conflicts=%d %v", conflicts, err)
	}
	response = f.request(http.MethodGet, "/v1/service-controls", "", handle, nil)
	check(response, 200, "")
	if response.Body.String() != "{\"controls\":[],\"next_after\":null}\n" {
		t.Fatalf("empty page: %s", response.Body)
	}
	response = f.request(http.MethodPost, "/v1/service-bindings/unknown%2Fbinding:retire", "", handle, nil)
	check(response, 200, "")
	assertContractSchema(t, "/components/schemas/BindingRetirementResult", response.Body.Bytes())
	if !strings.Contains(response.Body.String(), `"member_id":null`) || !strings.Contains(response.Body.String(), `"control_owner":null`) {
		t.Fatalf("tombstone: %s", response.Body)
	}
}

func TestCleanupHTTPStrictRequestsAndServiceAuthority(t *testing.T) {
	f := newAPIFixture(t, nil)
	handle, auth := installCleanupHTTPFixture(t, f)
	control, _ := cleanupHTTPControl(t, f, handle)
	path := "/v1/service-controls/" + control.ControlID + ":report-result"
	for _, body := range []string{
		`{}`, `null`, `{} {}`, `{"report_key":"a","report_key":"a"}`,
		`{"report_key":"rk","revision":1,"kind":"dismissal","outcome":"cleaned","links":[],"extra":1}`,
		`{"report_key":"bad key","revision":1,"kind":"dismissal","outcome":"cleaned","links":[]}`,
		`{"report_key":"rk","revision":0,"kind":"dismissal","outcome":"cleaned","links":[]}`,
		`{"report_key":"rk","revision":1,"kind":"dismissal","outcome":"cleaned"}`,
		`{"report_key":"rk","revision":1,"kind":"nope","outcome":"cleaned","links":[]}`,
		`{"report_key":"rk","revision":1,"kind":"dismissal","outcome":"cleaned","links":[{"resource":"native_session","resource_id":"r","action":"retain","disposition":"satisfied","item_state":"retained","reason":"x"}]}`,
		`{"report_key":"rk","revision":1,"kind":"dismissal","outcome":"cleaned","links":[{"resource":"native_session","resource_id":"r","action":"retain","disposition":"satisfied","item_state":null,"subject":{"namespace":"codex","value":"n"}}]}`,
		`{"report_key":"rk","revision":1,"kind":"dismissal","outcome":"cleaned","links":[{"resource":"native_session","resource_id":"r","action":"retain","disposition":"satisfied","item_state":"retained","reason":null,"subject":{"namespace":"codex","value":"n"}}]}`,
		`{"report_key":"rk","revision":1,"kind":"dismissal","outcome":"cleaned","links":[{"resource":"native_session","resource_id":"r","action":"retain","disposition":"satisfied","item_state":"retained","subject":null}]}`,
		`{"report_key":"rk","revision":1,"kind":"dismissal","outcome":"cleaned","links":[{"resource":"controller","resource_id":"r","action":"stop","disposition":"satisfied","item_state":null}]}`,
		`{"report_key":"rk","revision":1,"kind":"dismissal","outcome":"cleaned","links":[{"resource":"controller","resource_id":"r","action":"stop","disposition":"satisfied","reason":null}]}`,
		`{"report_key":"rk","revision":1,"kind":"dismissal","outcome":"cleaned","links":[{"resource":"controller","resource_id":"r","action":"stop","disposition":"satisfied","subject":null}]}`,
		`{"report_key":"rk","revision":1,"kind":"dismissal","outcome":"cleaned","links":[{"resource":"native_session","resource_id":"r","action":"retain","disposition":"satisfied","item_state":"retained","subject":{"namespace":"codex","value":"n","extra":1}}]}`,
	} {
		response := f.request(http.MethodPost, path, body, handle, nil)
		if response.Code != 400 || errorCode(t, response) != "invalid_request" {
			t.Fatalf("body %s: %d %s", body, response.Code, response.Body)
		}
	}
	for _, query := range []string{"?limit=0", "?limit=101", "?limit=1&limit=2", "?after=", "?after=bad", "?unknown=x", "?limit=%ZZ"} {
		response := f.request(http.MethodGet, "/v1/service-controls"+query, "", handle, nil)
		if response.Code != 400 {
			t.Fatalf("query %s: %d %s", query, response.Code, response.Body)
		}
	}
	for _, request := range []struct{ method, path, body string }{
		{"GET", "/v1/service-controls", "{}"}, {"POST", "/v1/service-controls/" + control.ControlID + ":consume", "{}"},
		{"POST", "/v1/service-bindings/binding:cleanup:retire", "{}"}, {"POST", path + "?x=1", "{}"},
	} {
		response := f.request(request.method, request.path, request.body, handle, nil)
		if response.Code != 400 {
			t.Fatalf("request %+v: %d %s", request, response.Code, response.Body)
		}
	}
	operator, _ := bootstrapOperator(t, f, true)
	for _, credential := range []string{"", operator} {
		response := f.request(http.MethodGet, "/v1/service-controls", "", credential, nil)
		if response.Code != 401 && response.Code != 403 {
			t.Fatalf("non-service: %d %s", response.Code, response.Body)
		}
	}
	auth.pluginID = "other.plugin"
	if response := f.request(http.MethodGet, "/v1/service-controls", "", handle, nil); response.Code != 403 {
		t.Fatalf("other plugin: %d %s", response.Code, response.Body)
	}
	auth.pluginID = "teamup.session-manager"
	if _, err := f.store.DB().Exec("UPDATE plugin_enablements SET enabled=0,disabled_at_us=created_at_us WHERE service_id=?", fixtureServiceID); err != nil {
		t.Fatal(err)
	}
	if response := f.request(http.MethodPost, "/v1/service-bindings/new:retire", "", handle, nil); response.Code != 401 {
		t.Fatalf("disabled service: %d %s", response.Code, response.Body)
	}
}

type cleanupHTTPHolds struct {
	WorkHolds
	deletes int
}

func (holds *cleanupHTTPHolds) DeleteWorkHold(_ context.Context, _ session.Credential, serviceID, holdID string) (plugins.WorkHold, error) {
	holds.deletes++
	now := time.Now().UTC()
	return plugins.WorkHold{ServiceID: serviceID, HoldID: holdID, CreatedAt: now, ReleasedAt: &now}, nil
}

func TestCleanupHTTPHoldDeleteSurvivesDrainWithoutUse(t *testing.T) {
	f, gate := gatedFixture(t)
	handle, _ := installCleanupHTTPFixture(t, f)
	holds := &cleanupHTTPHolds{}
	f.server.workHolds = holds
	f.server.ready = func() bool { return false }
	path := "/v1/services/" + fixtureServiceID + "/work-holds/launch:draining"
	if response := f.request(http.MethodDelete, path, "", handle, nil); response.Code != 503 || holds.deletes != 0 {
		t.Fatalf("startup delete: %d %s", response.Code, response.Body)
	}
	f.repo.BeginDrain()
	time.Sleep(2 * time.Millisecond)
	closing, ok := gate.TryClose()
	if !ok || !closing.Decide(activity.HoldCounts{}, nil) {
		t.Fatal("gate did not drain")
	}
	lastUse := gate.Snapshot().LastUse
	response := f.request(http.MethodDelete, path, "", handle, map[string]string{activity.IntentHeader: activity.IntentUse})
	if response.Code != 200 || holds.deletes != 1 || !gate.Snapshot().LastUse.Equal(lastUse) {
		t.Fatalf("drain delete: %d %s", response.Code, response.Body)
	}
	if response := f.request(http.MethodPut, path, "", handle, nil); response.Code != 503 {
		t.Fatalf("new hold: %d %s", response.Code, response.Body)
	}
}

func TestCleanupHTTPDrainIsPassiveButStartupStaysFenced(t *testing.T) {
	f, gate := gatedFixture(t)
	handle, _ := installCleanupHTTPFixture(t, f)
	control, claim := cleanupHTTPControl(t, f, handle)
	if _, err := f.store.DB().Exec("INSERT INTO service_work_holds(service_id,hold_id,created_at_us) VALUES(?,?,1)", fixtureServiceID, "ctl:"+control.ControlID); err != nil {
		t.Fatal(err)
	}
	f.server.ready = func() bool { return false }
	if response := f.request(http.MethodGet, "/v1/service-controls", "", handle, nil); response.Code != 503 {
		t.Fatalf("startup admitted: %d %s", response.Code, response.Body)
	}
	f.repo.BeginDrain()
	time.Sleep(2 * time.Millisecond)
	closing, ok := gate.TryClose()
	if !ok || !closing.Decide(activity.HoldCounts{}, nil) {
		t.Fatal("gate did not drain")
	}
	lastUse := gate.Snapshot().LastUse
	release, _ := json.Marshal(map[string]any{"member_id": claim.MemberID, "service_id": claim.Owner.ServiceID, "enablement_revision": claim.Owner.EnablementRevision, "binding_id": claim.Owner.BindingID, "acquisition_id": claim.Owner.AcquisitionID, "revision": claim.Owner.Revision})
	for _, request := range []struct{ method, path, body string }{
		{"GET", "/v1/service-controls", ""},
		{"POST", "/v1/service-controls/" + control.ControlID + ":consume", `{"obligation_id":"obligation-drain","obligation_revision":1,"hold_id":"ctl:` + control.ControlID + `"}`},
		{"POST", "/v1/service-bindings/binding:cleanup:retire", ""},
		{"POST", "/v1/managed/control-owners:inspect", `{"subject_namespace":"codex","subject_value":"native-cleanup"}`},
		{"POST", "/v1/managed/control-owners:release", string(release)},
		{"POST", "/v1/service-controls/" + control.ControlID + ":report-result", `{"report_key":"rk-http","revision":1,"kind":"dismissal","outcome":"cleaned","links":[{"resource":"native_session","resource_id":"res_native","action":"retain","disposition":"satisfied","item_state":"retained","subject":{"namespace":"codex","value":"native-cleanup"}}]}`},
	} {
		response := f.request(request.method, request.path, request.body, handle, map[string]string{activity.IntentHeader: activity.IntentUse})
		if response.Code != 200 {
			t.Fatalf("drain %+v: %d %s", request, response.Code, response.Body)
		}
	}
	if !gate.Snapshot().LastUse.Equal(lastUse) {
		t.Fatal("cleanup counted as a use")
	}
	for _, path := range []string{"/v1/managed/bindings:register", "/v1/managed/control-owners:claim"} {
		response := f.request(http.MethodPost, path, `{}`, handle, nil)
		if response.Code != 503 {
			t.Fatalf("new work during drain: %d %s", response.Code, response.Body)
		}
	}
}
