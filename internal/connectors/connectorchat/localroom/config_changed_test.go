package localroom

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
)

// A config.changed event makes the room re-read its snapshot, and the room's
// presentation settings follow the settings the snapshot carries.
func TestConfigChangedEventAppliesTheSnapshotSettings(t *testing.T) {
	changed := settings.Defaults()
	changed.MaxToolResultBytes = settings.Defaults().MaxToolResultBytes + 1024
	snapshot, err := settings.NewSnapshot(changed)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	room := testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		if request.Method != http.MethodGet || request.URL.Path != "/v1/snapshot" || request.Header.Get(connectorchat.IntentHeader) != connectorchat.IntentPassive {
			t.Errorf("config.changed side effect=%s %s %v", request.Method, request.URL.Path, request.Header)
		}
		served := policySnapshot(0, "")
		served.Settings = &snapshot
		body, _ := json.Marshal(served)
		return responseWith(200, string(body)), nil
	})})
	before, err := room.PresentationSettings(context.Background())
	if err != nil || before.MaxToolResultBytes == changed.MaxToolResultBytes {
		t.Fatalf("starting settings=%+v %v", before, err)
	}
	source := room.currentSession()
	if err := room.observeEvent(context.Background(), source, serverEvent{id: "7", kind: "durable.event", data: `{"event_type":"config.changed"}`}); err != nil {
		t.Fatal(err)
	}
	after, err := room.PresentationSettings(context.Background())
	if err != nil || calls != 1 || after.MaxToolResultBytes != changed.MaxToolResultBytes {
		t.Fatalf("calls=%d settings=%+v err=%v", calls, after, err)
	}
	if room.normalWake != nil || room.priorityWake != nil || room.eventCursor != 7 {
		t.Fatal("config.changed created a wake or lost its cursor")
	}
}

// A snapshot that carries no settings, or invalid ones, leaves the serving
// settings alone.
func TestSnapshotWithoutValidSettingsKeepsTheServingSettings(t *testing.T) {
	room := testRoom(&http.Client{})
	before, _ := room.PresentationSettings(context.Background())
	if err := room.applyContext(policySnapshot(0, ""), 1); err != nil {
		t.Fatal(err)
	}
	bad := settings.Snapshot{Revision: "x"}
	withBad := policySnapshot(0, "")
	withBad.Settings = &bad
	if err := room.applyContext(withBad, 1); err == nil {
		t.Fatal("invalid settings accepted")
	}
	after, _ := room.PresentationSettings(context.Background())
	if after != before {
		t.Fatalf("settings moved: %+v -> %+v", before, after)
	}
}
