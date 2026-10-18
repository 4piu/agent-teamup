package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/session"
)

type fakeLifecycleSettings struct {
	state    LifecycleSettingState
	err      error
	expected json.RawMessage
	value    string
	casErr   error
}

func (f *fakeLifecycleSettings) Get(context.Context) (LifecycleSettingState, error) {
	return f.state, f.err
}
func (f *fakeLifecycleSettings) CompareAndSet(_ context.Context, e json.RawMessage, v string) (LifecycleSettingState, error) {
	f.expected = append([]byte(nil), e...)
	f.value = v
	return f.state, f.casErr
}
func TestProjectLifecycleSettingsWireAndAuthorization(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	operator, _ := bootstrapOperator(t, fixture, true)
	agentResponse := fixture.joinAndBootstrap(`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"setting-agent","display_name":"Agent"}`)
	var agentSession struct {
		SessionHandle string `json:"session_handle"`
	}
	decodeResponse(t, agentResponse, &agentSession)
	agent := agentSession.SessionHandle
	fake := &fakeLifecycleSettings{state: LifecycleSettingState{State: "valid", Value: "last_state", Source: "default"}}
	fixture.server.lifecycleSettings = fake
	r := fixture.request(http.MethodGet, "/v1/project/agents-after-server-restart", "", operator, nil)
	if r.Code != 200 || r.Body.String() != `{"applies_from":"next_server_stop","source":"default","value":"last_state"}`+"\n" {
		t.Fatalf("get=%d %s", r.Code, r.Body.String())
	}
	r = fixture.request(http.MethodGet, "/v1/project/agents-after-server-restart", "", agent, nil)
	if r.Code != 403 {
		t.Fatalf("agent=%d %s", r.Code, r.Body.String())
	}
	r = fixture.request(http.MethodPut, "/v1/project/agents-after-server-restart", `{"value":"on","expected_value":"last_state"}`, agent, nil)
	if r.Code != 403 {
		t.Fatalf("agent put=%d %s", r.Code, r.Body.String())
	}
	fake.err = ErrConfigUnavailable
	r = fixture.request(http.MethodGet, "/v1/project/agents-after-server-restart", "", operator, nil)
	if r.Code != 503 || !strings.Contains(r.Body.String(), `"config_unavailable"`) {
		t.Fatalf("unavailable get=%d %s", r.Code, r.Body.String())
	}
	fake.err = nil
	fake.state = LifecycleSettingState{State: "invalid", Stored: json.RawMessage(`3`)}
	r = fixture.request(http.MethodGet, "/v1/project/agents-after-server-restart", "", operator, nil)
	if r.Code != 409 || r.Body.String() != `{"error":{"code":"setting_invalid"},"stored":3}`+"\n" {
		t.Fatalf("invalid=%d %s", r.Code, r.Body.String())
	}
	for _, body := range []string{`{"value":"on"}`, `{"value":"bad","expected_value":null}`, `{"value":"on","expected_value":null,"extra":1}`} {
		r = fixture.request(http.MethodPut, "/v1/project/agents-after-server-restart", body, operator, nil)
		if r.Code != 400 {
			t.Fatalf("body=%s response=%d %s", body, r.Code, r.Body.String())
		}
	}
	fake.state = LifecycleSettingState{State: "valid", Value: "on", Source: "config"}
	r = fixture.request(http.MethodPut, "/v1/project/agents-after-server-restart", `{"value":"on","expected_value":null}`, operator, nil)
	if r.Code != 200 || string(fake.expected) != "null" || fake.value != "on" {
		t.Fatalf("put=%d %s expected=%s", r.Code, r.Body.String(), fake.expected)
	}
	fake.casErr = &SettingChangedError{Current: LifecycleSettingState{State: "invalid", Stored: json.RawMessage(`"sometimes"`)}}
	r = fixture.request(http.MethodPut, "/v1/project/agents-after-server-restart", `{"value":"off","expected_value":"on"}`, operator, nil)
	if r.Code != 409 || r.Body.String() != `{"current":{"state":"invalid","stored":"sometimes"},"error":{"code":"setting_changed"}}`+"\n" {
		t.Fatalf("changed=%d %s", r.Code, r.Body.String())
	}
	fake.casErr = ErrConfigUnavailable
	r = fixture.request(http.MethodPut, "/v1/project/agents-after-server-restart", `{"value":"off","expected_value":"on"}`, operator, nil)
	if r.Code != 503 {
		t.Fatalf("unavailable=%d %s", r.Code, r.Body.String())
	}
	fake.casErr = errors.New("boom")
	r = fixture.request(http.MethodPut, "/v1/project/agents-after-server-restart", `{"value":"off","expected_value":"on"}`, operator, nil)
	if r.Code != 500 {
		t.Fatalf("internal=%d %s", r.Code, r.Body.String())
	}
}

func TestLifecycleBusyWritesOnlyForLiveRequest(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	fixture.server.lifecycleSettings = &fakeLifecycleSettings{casErr: ErrLifecycleBusy}
	body := `{"value":"on","expected_value":"last_state"}`
	body = strings.ReplaceAll(body, `"`, `"`)
	invoke := func(ctx context.Context) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/v1/project/agents-after-server-restart", strings.NewReader(body)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		fixture.server.putAgentsAfterServerRestart(out, req, session.Session{Role: session.RoleOperator}, chatActor{})
		return out
	}
	live := invoke(context.Background())
	if live.Code != http.StatusServiceUnavailable || !strings.Contains(live.Body.String(), `"lifecycle_busy"`) {
		t.Fatalf("live=%d %s", live.Code, live.Body.String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	gone := invoke(ctx)
	if gone.Body.Len() != 0 {
		t.Fatalf("gone status=%d body=%s", gone.Code, gone.Body.String())
	}
}
