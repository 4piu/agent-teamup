package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
)

const fixtureServiceID = "svc_00000000000000000000000000"

type fixtureServiceDirectory struct {
	handle      string
	publication plugins.ServicePublicationRequest
}

func (fixture *fixtureServiceDirectory) Services(context.Context) ([]plugins.ServiceView, error) {
	return []plugins.ServiceView{{
		ServiceID: fixtureServiceID, PluginID: "fixture.service", RuntimeState: plugins.RuntimeRunning,
		EnablementRevision: 1, Availability: plugins.ServiceAvailabilityReady, Operations: []plugins.Operation{},
	}}, nil
}

func (fixture *fixtureServiceDirectory) Service(_ context.Context, serviceID string) (plugins.ServiceView, error) {
	return plugins.ServiceView{
		ServiceID: serviceID, PluginID: "fixture.service", RuntimeState: plugins.RuntimeRunning,
		EnablementRevision: 1, Availability: plugins.ServiceAvailabilityReady, Operations: []plugins.Operation{},
	}, nil
}

func (fixture *fixtureServiceDirectory) PublishService(
	_ context.Context,
	credential session.Credential,
	serviceID string,
	request plugins.ServicePublicationRequest,
) (plugins.ServicePublication, error) {
	if string(credential) != fixture.handle {
		return plugins.ServicePublication{}, session.ErrUnauthenticated
	}
	if request.Ready == nil || request.Operations == nil {
		return plugins.ServicePublication{}, plugins.ErrServicePublicationInvalid
	}
	fixture.publication = request
	return plugins.ServicePublication{
		ServiceID: serviceID, PluginID: "fixture.service", Ready: *request.Ready,
		Operations: []plugins.Operation{}, SessionExpiresAt: time.Now().Add(time.Minute),
	}, nil
}

func TestServiceDirectorySeparatesRoomReadsFromServicePublication(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	serviceHandle := strings.Repeat("A", 43)
	directory := &fixtureServiceDirectory{handle: serviceHandle}
	fixture.server.serviceDirectory = directory
	operator, _ := bootstrapOperator(t, fixture, false)

	if response := fixture.request(http.MethodGet, "/v1/services", "", operator, nil); response.Code != http.StatusOK {
		t.Fatalf("list services status=%d body=%s", response.Code, response.Body.String())
	}
	if response := fixture.request(http.MethodGet, "/v1/services/"+fixtureServiceID, "", operator, nil); response.Code != http.StatusOK {
		t.Fatalf("get service status=%d body=%s", response.Code, response.Body.String())
	}
	body := `{"ready":true,"operations":[]}`
	response := fixture.request(http.MethodPost, "/v1/services/"+fixtureServiceID+":health-and-operations", body, serviceHandle, nil)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" ||
		response.Header().Get("Teamup-Session-Expires-At") == "" ||
		directory.publication.Ready == nil || !*directory.publication.Ready {
		t.Fatalf("publish status=%d publication=%#v body=%s", response.Code, directory.publication, response.Body.String())
	}
	if response := fixture.request(http.MethodPost, "/v1/services/"+fixtureServiceID+":health-and-operations", body, operator, nil); response.Code != http.StatusUnauthorized {
		t.Fatalf("operator publication status=%d body=%s", response.Code, response.Body.String())
	}
	for _, request := range []struct {
		method, path, body string
		headers            map[string]string
	}{
		{http.MethodGet, "/v1/members", "", nil},
		{http.MethodPost, "/v1/session:heartbeat", "", nil},
		{http.MethodDelete, "/v1/session", "", nil},
		{http.MethodGet, "/v1/plugins", "", nil},
		{http.MethodGet, "/v1/services", "", nil},
		{http.MethodPost, "/v1/members/mem_00000000000000000000000000/inbox:acknowledge", `{"ids":["msg_00000000000000000000000000"]}`, nil},
		{http.MethodGet, "/v1/events?after_sequence=0", "", map[string]string{"Accept": "text/event-stream"}},
	} {
		response := fixture.request(request.method, request.path, request.body, serviceHandle, request.headers)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("service credential reached %s %s: status=%d body=%s", request.method, request.path, response.Code, response.Body.String())
		}
	}
}

func TestServicePublicationRequiresStrictBoundedBody(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle := strings.Repeat("A", 43)
	fixture.server.serviceDirectory = &fixtureServiceDirectory{handle: handle}
	for _, body := range []string{
		`{"ready":true}`,
		`{"operations":[]}`,
		`{"ready":null,"operations":[]}`,
		`{"ready":true,"operations":[],"extra":true}`,
		`{"ready":true,"operations":[]} trailing`,
	} {
		response := fixture.request(http.MethodPost, "/v1/services/"+fixtureServiceID+":health-and-operations", body, handle, nil)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("body=%q status=%d response=%s", body, response.Code, response.Body.String())
		}
	}
	response := fixture.request(http.MethodPost, "/v1/services/"+fixtureServiceID+":health-and-operations",
		`{"ready":true,"operations":[],"padding":"`+strings.Repeat("x", maxAgentStatusBodyBytes)+`"}`, handle, nil)
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized publication status=%d response=%s", response.Code, response.Body.String())
	}
}

func TestServiceContextRequiresCurrentServiceCredential(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	serviceHandle, auth := installHTTPBridgeFixture(t, fixture)
	auth.revision = 7
	auth.intentionalStopCount = 4
	operator, _ := bootstrapOperator(t, fixture, false)

	response := fixture.request(http.MethodGet, "/v1/session/service-context", "", serviceHandle, nil)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" ||
		response.Body.String() != `{"service_id":"`+fixtureServiceID+`","enablement_revision":7,"intentional_stop_count":4,`+
			`"agents_after_server_restart":"last_state","launch_purpose":"server_start"}`+"\n" {
		t.Fatalf("service context status=%d headers=%v body=%s", response.Code, response.Header(), response.Body.String())
	}
	for _, request := range []struct {
		name, path, handle string
		want               int
	}{
		{name: "missing", path: "/v1/session/service-context", want: http.StatusUnauthorized},
		{name: "operator", path: "/v1/session/service-context", handle: operator, want: http.StatusUnauthorized},
		{name: "query", path: "/v1/session/service-context?extra=1", handle: serviceHandle, want: http.StatusBadRequest},
	} {
		t.Run(request.name, func(t *testing.T) {
			response := fixture.request(http.MethodGet, request.path, "", request.handle, nil)
			if response.Code != request.want {
				t.Fatalf("status=%d want=%d body=%s", response.Code, request.want, response.Body.String())
			}
		})
	}
}

func TestServiceRoutesPreserveMethodMismatchSemantics(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	fixture.server.serviceDirectory = &fixtureServiceDirectory{handle: strings.Repeat("A", 43)}
	operator, _ := bootstrapOperator(t, fixture, false)
	for _, request := range []struct{ method, path string }{
		{http.MethodPost, "/v1/services/" + fixtureServiceID},
		{http.MethodGet, "/v1/services/" + fixtureServiceID + ":health-and-operations"},
		{http.MethodPost, "/v1/session/service-context"},
	} {
		response := fixture.request(request.method, request.path, "", operator, nil)
		if response.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s status=%d body=%s", request.method, request.path, response.Code, response.Body.String())
		}
	}
}
