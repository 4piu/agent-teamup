package httpapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/activity"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
)

func installCleanupHTTPFixture(t *testing.T, f *apiFixture) (string, *fixtureServiceAuthentication) {
	t.Helper()
	handle, auth := installHTTPBridgeFixture(t, f)
	auth.pluginID = "teamup.session-manager"
	if _, err := f.store.DB().Exec("UPDATE plugin_enablements SET plugin_id=? WHERE service_id=?", auth.pluginID, fixtureServiceID); err != nil {
		t.Fatal(err)
	}
	return handle, auth
}

type cleanupHTTPHolds struct {
	WorkHolds
	deletes int
}

func (holds *cleanupHTTPHolds) DeleteWorkHold(_ context.Context, _ session.Credential, serviceID, holdID string) (plugins.WorkHold, error) {
	holds.deletes++
	now := time.Now().UTC()
	return plugins.WorkHold{ServiceID: serviceID, HoldID: holdID, CreatedAt: now, ReleasedAt: &now}, nil
}

func TestCleanupHTTPHoldDeleteSurvivesDrainWithoutUse(t *testing.T) {
	f, gate := gatedFixture(t)
	handle, _ := installCleanupHTTPFixture(t, f)
	holds := &cleanupHTTPHolds{}
	f.server.workHolds = holds
	f.server.ready = func() bool { return false }
	path := "/v1/services/" + fixtureServiceID + "/work-holds/launch:draining"
	if response := f.request(http.MethodDelete, path, "", handle, nil); response.Code != 503 || holds.deletes != 0 {
		t.Fatalf("startup delete: %d %s", response.Code, response.Body)
	}
	f.repo.BeginDrain()
	time.Sleep(2 * time.Millisecond)
	closing, ok := gate.TryClose()
	if !ok || !closing.Decide(activity.HoldCounts{}, nil) {
		t.Fatal("gate did not drain")
	}
	lastUse := gate.Snapshot().LastUse
	response := f.request(http.MethodDelete, path, "", handle, map[string]string{activity.IntentHeader: activity.IntentUse})
	if response.Code != 200 || holds.deletes != 1 || !gate.Snapshot().LastUse.Equal(lastUse) {
		t.Fatalf("drain delete: %d %s", response.Code, response.Body)
	}
	if response := f.request(http.MethodPut, path, "", handle, nil); response.Code != 503 {
		t.Fatalf("new hold: %d %s", response.Code, response.Body)
	}
}
