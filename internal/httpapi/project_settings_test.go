package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/settings"
)

type fixedProjectSettingsReader struct{ saved SavedProjectSettings }

func (reader fixedProjectSettingsReader) ReadProjectSettings(context.Context) SavedProjectSettings {
	return reader.saved
}

func TestProjectSettingsReportsEffectiveSavedAndInvalidState(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, _ := bootstrapOperator(t, fixture, false)
	effective := settings.Defaults()
	effective.MaxToolResultBytes += 2000
	fixture.server.settingsSnapshot, _ = settings.NewSnapshot(effective)

	savedValues := settings.Defaults()
	savedValues.MaxToolResultBytes += 1000
	savedSnapshot, _ := settings.NewSnapshot(savedValues)
	fixture.server.projectSettings = fixedProjectSettingsReader{SavedProjectSettings{
		State: "valid", Revision: &savedSnapshot.Revision, RoomValues: &savedSnapshot.Values,
		Lifecycle: map[string]any{"dormant_probe_interval_ms": int64(1000), "on_demand": true, "agents_after_server_restart": "last_state"},
	}}
	response := fixture.request(http.MethodGet, "/v1/project/settings", "", handle, map[string]string{"Teamup-Intent": "passive"})
	if response.Code != http.StatusOK {
		t.Fatalf("settings=%d %s", response.Code, response.Body.String())
	}
	var document ProjectSettingsDocument
	decodeResponse(t, response, &document)
	if !document.RestartNeeded || document.Effective.Revision != fixture.server.settingsSnapshot.Revision || document.Saved.Revision == nil || *document.Saved.Revision != savedSnapshot.Revision {
		t.Fatalf("settings document=%+v", document)
	}

	message := "max_tool_result_bytes must be positive"
	fixture.server.projectSettings = fixedProjectSettingsReader{SavedProjectSettings{State: "invalid", Lifecycle: map[string]any{"dormant_probe_interval_ms": int64(1000), "on_demand": true, "agents_after_server_restart": nil}, Error: &message}}
	response = fixture.request(http.MethodGet, "/v1/project/settings", "", handle, map[string]string{"Teamup-Intent": "passive"})
	decodeResponse(t, response, &document)
	if !document.RestartNeeded || document.Saved.State != "invalid" || document.Saved.Revision != nil || document.Saved.RoomValues != nil || document.Saved.Error == nil {
		t.Fatalf("invalid saved settings=%+v", document)
	}
}
