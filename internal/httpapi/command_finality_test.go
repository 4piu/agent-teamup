package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/plugins"
)

func TestServiceCommandHTTPProjectsExplicitFinality(t *testing.T) {
	api := newAPIFixture(t, nil)
	operator, _ := bootstrapOperator(t, api, false)
	commands := newFixtureServiceCommands("unused")
	api.server.serviceCommands = commands
	for _, state := range []plugins.ServiceCommandState{
		plugins.ServiceCommandAccepted, plugins.ServiceCommandDispatched,
		plugins.ServiceCommandOutcomeUnknown, plugins.ServiceCommandSucceeded, plugins.ServiceCommandFailed,
	} {
		t.Run(string(state), func(t *testing.T) {
			commands.command.State = state
			response := api.request(http.MethodGet, "/v1/service-commands/"+fixtureCommandID, "", operator, nil)
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			var document struct {
				Command map[string]json.RawMessage `json:"command"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &document); err != nil {
				t.Fatal(err)
			}
			if _, exists := document.Command["request_outcome"]; exists {
				t.Fatal("removed request_outcome is present")
			}
			encoded, err := json.Marshal(document.Command)
			if err != nil {
				t.Fatal(err)
			}
			assertContractSchema(t, "/components/schemas/ServiceCommand", encoded)
		})
	}
}
