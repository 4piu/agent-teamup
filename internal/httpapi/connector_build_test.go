package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/buildinfo"
)

const (
	buildSubject    = "123e4567-e89b-12d3-a456-426614174000"
	buildServerRev  = "0123456789abcdef0123456789abcdef01234567"
	buildConnectRev = "fedcba9876543210fedcba9876543210fedcba98"
)

func buildBootstrap(extra string) string {
	return `{"adapter_id":"teamup.codex","adapter_version":"1","subject_namespace":"codex","subject_value":"` + buildSubject + `","display_name":"Codex"` + extra + `}`
}

// An external connector's {revision, dirty} reaches the member projection in
// the bootstrap response and in the member list, as a read-only state.
func TestAgentBootstrapReportsTheConnectorBuildState(t *testing.T) {
	for name, test := range map[string]struct {
		report string
		want   string
	}{
		"same":      {`,"connector_build":{"revision":"` + buildServerRev + `","dirty":false}`, "same"},
		"different": {`,"connector_build":{"revision":"` + buildConnectRev + `","dirty":false}`, "different"},
		"dirty":     {`,"connector_build":{"revision":"` + buildConnectRev + `","dirty":true}`, "unknown"},
		"old":       {``, "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
			f.repo.SetServerBuild(buildinfo.Identity{Revision: buildServerRev})
			// The join route takes no build report; only the attach does.
			f.request(http.MethodPost, "/v1/sessions/agent:join", strings.Replace(buildBootstrap(""), `"display_name":"Codex"`, `"display_name":"Codex","idempotency_key":"fixture-join"`, 1), "", nil)
			response := f.request(http.MethodPost, "/v1/sessions/agent", buildBootstrap(test.report), "", nil)
			if response.Code != http.StatusCreated {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			var bootstrap struct {
				Member map[string]any `json:"member"`
			}
			decodeResponse(t, response, &bootstrap)
			if bootstrap.Member["connector_build_state"] != test.want {
				t.Fatalf("bootstrap member = %v", bootstrap.Member)
			}
			members, err := f.repo.ListMembers(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			var listed json.RawMessage
			for _, member := range members {
				if encoded, _ := json.Marshal(member); strings.Contains(string(encoded), `"kind":"agent"`) {
					listed = encoded
				}
			}
			if !strings.Contains(string(listed), `"connector_build_state":"`+test.want+`"`) {
				t.Fatalf("listed member = %s", listed)
			}
		})
	}
}

// A malformed report, a report beside a managed owner and an unknown field
// are refused before any session exists.
func TestAgentBootstrapRefusesAMalformedConnectorBuild(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	for name, extra := range map[string]string{
		"no dirty":      `,"connector_build":{"revision":"` + buildServerRev + `"}`,
		"empty":         `,"connector_build":{"revision":"","dirty":false}`,
		"long":          `,"connector_build":{"revision":"` + strings.Repeat("a", 129) + `","dirty":false}`,
		"padded":        `,"connector_build":{"revision":" abc","dirty":false}`,
		"unknown field": `,"connector_build":{"revision":"` + buildServerRev + `","dirty":false,"state":"same"}`,
		"with managed":  `,"connector_build":{"revision":"` + buildServerRev + `","dirty":false},"managed_owner":{"binding_id":"b","acquisition_id":"a","revision":1}`,
	} {
		response := f.request(http.MethodPost, "/v1/sessions/agent", buildBootstrap(extra), "", nil)
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s: status=%d body=%s", name, response.Code, response.Body.String())
		}
	}
}

// The refusal for a priority outside the accepted set names the reconnect
// step for a connector from an older build.
func TestMessageRefusalForAnUnknownPriorityNamesTheReconnectStep(t *testing.T) {
	f := newAPIFixture(t, nil)
	handle, _ := bootstrapOperator(t, f, true)
	response := f.request(http.MethodPost, "/v1/messages",
		`{"channel_id":"chn_x","recipient_member_ids":["mem_x"],"priority":"priority","content":{"format":"text/plain","text":"hi"}}`, handle, map[string]string{"Idempotency-Key": "retired-priority"})
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "reconnect its MCP server") || !strings.Contains(response.Body.String(), "urgent, normal or low") {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}
