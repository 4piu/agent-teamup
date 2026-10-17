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
		plugins.ServiceCommandAccepted, plugins.ServiceCommandDispatched, plugins.ServiceCommandCancelling,
		plugins.ServiceCommandOutcomeUnknown, plugins.ServiceCommandSucceeded, plugins.ServiceCommandFailed,
		plugins.ServiceCommandCancelled, plugins.ServiceCommandForced,
	} {
		t.Run(string(state), func(t *testing.T) {
			commands.command.State = state
			commands.command.RequestOutcome = nil
			final := state == plugins.ServiceCommandSucceeded || state == plugins.ServiceCommandFailed || state == plugins.ServiceCommandCancelled || state == plugins.ServiceCommandForced
			if final {
				value := state
				commands.command.RequestOutcome = &value
			}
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
			want := "null"
			if final {
				want = `"` + string(state) + `"`
			}
			if got := string(document.Command["request_outcome"]); got != want {
				t.Fatalf("state=%s request_outcome=%s, want %s", state, got, want)
			}
			encoded, err := json.Marshal(document.Command)
			if err != nil {
				t.Fatal(err)
			}
			assertContractSchema(t, "/components/schemas/ServiceCommand", encoded)
		})
	}
}
