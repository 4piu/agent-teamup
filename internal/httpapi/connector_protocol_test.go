package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestConnectorProtocolRequiredOnBootstrapRoutes(t *testing.T) {
	const message = `"message":"Teamup was updated. Restart this app to reconnect."`
	for _, value := range []string{"", `,"connector_protocol":0`} {
		t.Run(fmt.Sprintf("agent_%q", value), func(t *testing.T) {
			fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
			body := strings.TrimSuffix(buildBootstrap(""), "}") + value + "}"
			response := fixture.rawRequest(http.MethodPost, "/v1/sessions/agent", body, "", nil)
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"teamup_updated"`) || !strings.Contains(response.Body.String(), message) {
				t.Fatalf("agent bootstrap = %d %s", response.Code, response.Body.String())
			}
			if !strings.Contains(response.Body.String(), `"min_connector_protocol":1`) || !strings.Contains(response.Body.String(), `"connector_protocol":1`) {
				t.Fatalf("refusal details lack the room's minimum and current protocol: %s", response.Body.String())
			}
		})
	}

	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	response := fixture.rawRequest(http.MethodPost, "/v1/sessions/operator", `{"attach_human":true}`, "", nil)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"teamup_updated"`) || !strings.Contains(response.Body.String(), message) {
		t.Fatalf("operator bootstrap = %d %s", response.Code, response.Body.String())
	}
}

// A client newer than the room's minimum is accepted: the check is a minimum,
// not an exact match.
func TestNewerConnectorProtocolIsAccepted(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	for _, protocol := range []int{1, 2} {
		response := fixture.rawRequest(http.MethodPost, "/v1/sessions/operator", fmt.Sprintf(`{"attach_human":false,"connector_protocol":%d}`, protocol), "", nil)
		if response.Code != http.StatusCreated {
			t.Fatalf("operator bootstrap with protocol %d = %d %s", protocol, response.Code, response.Body.String())
		}
		if !strings.Contains(response.Body.String(), `"connector_protocol":1`) || !strings.Contains(response.Body.String(), `"min_connector_protocol":1`) {
			t.Fatalf("operator bootstrap response omits the room's protocol fields: %s", response.Body.String())
		}
	}
}

// The field is a whole number from 0 to 2^53-1. Anything else is malformed and
// gets 400 invalid_request naming connector_protocol; 0 and a missing field are
// an older client and keep 409; there is no other upper bound.
func TestConnectorProtocolMalformedValuesAreInvalidRequests(t *testing.T) {
	for name, value := range map[string]string{
		"negative": `-1`, "null": `null`, "above 2^53-1": `9007199254740992`, "fraction": `1.5`, "text": `"1"`, "exponent": `1e2`, "object": `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
			for _, route := range []struct{ path, body string }{
				{"/v1/sessions/operator", `{"attach_human":false,"connector_protocol":` + value + `}`},
				{"/v1/sessions/agent", strings.TrimSuffix(buildBootstrap(""), "}") + `,"connector_protocol":` + value + `}`},
				{"/v1/sessions/agent:join", `{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"malformed","display_name":"Worker","idempotency_key":"malformed-protocol","connector_protocol":` + value + `}`},
			} {
				response := fixture.rawRequest(http.MethodPost, route.path, route.body, "", nil)
				if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"invalid_request"`) ||
					!strings.Contains(response.Body.String(), "connector_protocol") {
					t.Fatalf("%s %s = %d %s, want 400 invalid_request naming connector_protocol", route.path, value, response.Code, response.Body.String())
				}
			}
		})
	}
}

func TestConnectorProtocolZeroAndMissingStillAnOlderClient(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	for _, body := range []string{`{"attach_human":false}`, `{"attach_human":false,"connector_protocol":0}`} {
		response := fixture.rawRequest(http.MethodPost, "/v1/sessions/operator", body, "", nil)
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"teamup_updated"`) {
			t.Fatalf("%s = %d %s, want 409 teamup_updated", body, response.Code, response.Body.String())
		}
	}
	for _, accepted := range []string{`9007199254740991`, `1099511627776`} {
		response := fixture.rawRequest(http.MethodPost, "/v1/sessions/operator", `{"attach_human":false,"connector_protocol":`+accepted+`}`, "", nil)
		if response.Code != http.StatusCreated {
			t.Fatalf("protocol %s = %d %s, want it accepted (no upper bound below 2^53)", accepted, response.Code, response.Body.String())
		}
	}
}
