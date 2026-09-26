package httpapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
)

type fixturePluginAdministration struct {
	status        plugins.PluginStatus
	enableRequest plugins.EnableRequest
	enableActor   session.Session
	disableActor  session.Session
	processActor  session.Session
	processAction string
}

func (fixture *fixturePluginAdministration) Statuses(context.Context) ([]plugins.PluginStatus, error) {
	return []plugins.PluginStatus{fixture.status}, nil
}

func (fixture *fixturePluginAdministration) Status(_ context.Context, pluginID string) (plugins.PluginStatus, error) {
	status := fixture.status
	status.PluginID = pluginID
	return status, nil
}

func (fixture *fixturePluginAdministration) Enable(_ context.Context, actor session.Session, pluginID string, request plugins.EnableRequest) (plugins.EnablementResult, error) {
	fixture.enableActor = actor
	fixture.enableRequest = request
	return plugins.EnablementResult{Changed: true, Enablement: fixtureEnablement(pluginID, true)}, nil
}

func (fixture *fixturePluginAdministration) Disable(_ context.Context, actor session.Session, pluginID string) (plugins.EnablementResult, error) {
	fixture.disableActor = actor
	return plugins.EnablementResult{Changed: true, Enablement: fixtureEnablement(pluginID, false)}, nil
}

func (fixture *fixturePluginAdministration) Run(_ context.Context, actor session.Session, pluginID string) (plugins.ProcessStatus, error) {
	fixture.processActor, fixture.processAction = actor, "run"
	return fixtureProcessStatus(pluginID), nil
}

func (fixture *fixturePluginAdministration) Stop(_ context.Context, actor session.Session, pluginID string) (plugins.ProcessStatus, error) {
	fixture.processActor, fixture.processAction = actor, "stop"
	return fixtureProcessStatus(pluginID), nil
}

func (fixture *fixturePluginAdministration) Restart(_ context.Context, actor session.Session, pluginID string) (plugins.ProcessStatus, error) {
	fixture.processActor, fixture.processAction = actor, "restart"
	return fixtureProcessStatus(pluginID), nil
}

func fixtureProcessStatus(pluginID string) plugins.ProcessStatus {
	return plugins.ProcessStatus{PluginID: pluginID, ServiceID: "svc_00000000000000000000000000", Generation: 1, State: plugins.RuntimeExited}
}

func fixtureEnablement(pluginID string, enabled bool) plugins.Enablement {
	now := time.Unix(1_700_000_000, 0).UTC()
	value := plugins.Enablement{
		PluginID: pluginID, ComponentKind: plugins.ComponentService,
		ServiceID: "svc_00000000000000000000000000", StartupMode: plugins.StartupManual,
		ApprovedPermissions: []plugins.Permission{plugins.PermissionServicePublish},
		RegistrationPath:    "/plugin/manifest.json", RegistrationRevision: 1,
		Revision: 1, Enabled: enabled, EnabledAt: now, UpdatedAt: now,
	}
	if !enabled {
		value.DisabledAt = now
	}
	return value
}

func TestPluginAdministrationRoutesRequireOperatorAndStrictBodies(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	administration := &fixturePluginAdministration{status: plugins.PluginStatus{
		State: plugins.PluginStateRegistered, PluginID: "fixture.service",
		RequestedPermissions: []plugins.Permission{plugins.PermissionServicePublish},
		ApprovedPermissions:  []plugins.Permission{}, EffectivePermissions: []plugins.Permission{},
	}}
	fixture.server.pluginAdministration = administration
	foregroundDeltas := []int{}
	fixture.server.onForegroundChanged = func(delta int) { foregroundDeltas = append(foregroundDeltas, delta) }
	operator, _ := bootstrapOperator(t, fixture, false)

	if response := fixture.request(http.MethodGet, "/v1/plugins", "", operator, nil); response.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", response.Code, response.Body.String())
	}
	if response := fixture.request(http.MethodGet, "/v1/plugins/fixture.service", "", operator, nil); response.Code != http.StatusOK {
		t.Fatalf("get status=%d body=%s", response.Code, response.Body.String())
	}
	for _, body := range []string{
		`{"expected_revision":0,"approved_permissions":[]}`,
		`{"expected_revision":0,"approved_managed_adapters":[]}`,
		`{"expected_revision":0,"approved_permissions":[],"approved_managed_adapters":[],"extra":true}`,
		`{"expected_revision":-1,"approved_permissions":[],"approved_managed_adapters":[]}`,
		`{"expected_revision":0,"startup_mode":"manual","approved_permissions":[],"approved_managed_adapters":[]}`,
		`{"expected_revision":0,"config_path":null,"approved_permissions":[],"approved_managed_adapters":[]}`,
	} {
		response := fixture.request(http.MethodPut, "/v1/plugins/fixture.service/enablement", body, operator, nil)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("strict enable body=%s status=%d response=%s", body, response.Code, response.Body.String())
		}
	}
	valid := `{"expected_revision":0,"approved_permissions":["service.publish"],"approved_managed_adapters":[]}`
	response := fixture.request(http.MethodPut, "/v1/plugins/fixture.service/enablement", valid, operator, nil)
	if response.Code != http.StatusOK || administration.enableActor.Role != session.RoleOperator ||
		administration.enableRequest.StartupMode != "" || administration.enableRequest.ConfigPath != "" ||
		len(administration.enableRequest.ApprovedPermissions) != 1 || administration.enableRequest.ApprovedPermissions[0] != plugins.PermissionServicePublish {
		t.Fatalf("enable status=%d request=%#v actor=%#v body=%s", response.Code, administration.enableRequest, administration.enableActor, response.Body.String())
	}
	response = fixture.request(http.MethodPost, "/v1/plugins/fixture.service:disable", "", operator, nil)
	if response.Code != http.StatusOK || administration.disableActor.Role != session.RoleOperator {
		t.Fatalf("disable status=%d actor=%#v body=%s", response.Code, administration.disableActor, response.Body.String())
	}
	for _, action := range []string{"run", "stop", "restart"} {
		response = fixture.request(http.MethodPost, "/v1/plugins/fixture.service:"+action, "", operator, nil)
		if response.Code != http.StatusOK || administration.processActor.Role != session.RoleOperator || administration.processAction != action {
			t.Fatalf("%s status=%d action=%q body=%s", action, response.Code, administration.processAction, response.Body.String())
		}
	}
	if len(foregroundDeltas) != 2 || foregroundDeltas[0] != 1 || foregroundDeltas[1] != -1 {
		t.Fatalf("foreground demand transitions = %v", foregroundDeltas)
	}

	agentResponse := fixture.request(http.MethodPost, "/v1/sessions/agent",
		`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"plugin-agent","display_name":"Agent"}`, "", nil)
	var agent struct {
		SessionHandle string `json:"session_handle"`
	}
	decodeResponse(t, agentResponse, &agent)
	if response := fixture.request(http.MethodGet, "/v1/plugins", "", agent.SessionHandle, nil); response.Code != http.StatusForbidden {
		t.Fatalf("agent list status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestPluginAdministrationUnavailableIsExplicit(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	operator, _ := bootstrapOperator(t, fixture, false)
	response := fixture.request(http.MethodGet, "/v1/plugins", "", operator, nil)
	if response.Code != http.StatusServiceUnavailable || response.Body.String() == "" {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}
