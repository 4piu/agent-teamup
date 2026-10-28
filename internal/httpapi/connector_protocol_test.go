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
