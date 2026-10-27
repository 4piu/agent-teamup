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
	for _, value := range []string{"", `,"connector_protocol":0`, `,"connector_protocol":2`} {
		t.Run(fmt.Sprintf("agent_%q", value), func(t *testing.T) {
			fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
			body := strings.TrimSuffix(buildBootstrap(""), "}") + value + "}"
			response := fixture.rawRequest(http.MethodPost, "/v1/sessions/agent", body, "", nil)
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"teamup_updated"`) || !strings.Contains(response.Body.String(), message) {
				t.Fatalf("agent bootstrap = %d %s", response.Code, response.Body.String())
			}
		})
	}

	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	response := fixture.rawRequest(http.MethodPost, "/v1/sessions/operator", `{"attach_human":true}`, "", nil)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"teamup_updated"`) || !strings.Contains(response.Body.String(), message) {
		t.Fatalf("operator bootstrap = %d %s", response.Code, response.Body.String())
	}
}
