package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/settings"
)

// The snapshot carries the settings the room is serving now, so a connector
// that re-reads it after config.changed sees the new values.
func TestSnapshotCarriesTheServingSettings(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	agent, _ := bootstrapTestAgent(t, fixture, "snapshot-settings")
	response := fixture.request(http.MethodGet, "/v1/snapshot", "", agent, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("snapshot status=%d body=%s", response.Code, response.Body.String())
	}
	assertContractSchema(t, "/components/schemas/Snapshot", response.Body.Bytes())
	var document snapshotDocument
	decodeResponse(t, response, &document)
	want, _ := settings.NewSnapshot(settings.Defaults())
	if document.Settings.Revision != want.Revision || document.Settings.Values != want.Values {
		t.Fatalf("snapshot settings=%+v want %+v", document.Settings, want)
	}
}
