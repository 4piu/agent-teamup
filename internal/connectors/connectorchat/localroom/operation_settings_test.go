package localroom

import (
	"context"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
)

func TestOperationSettingsStayBoundToServingGeneration(t *testing.T) {
	oldValues := settings.Defaults()
	oldValues.MaxToolResultBytes += 1000
	oldSnapshot, err := settings.NewSnapshot(oldValues)
	if err != nil {
		t.Fatal(err)
	}
	newValues := settings.Defaults()
	newValues.MaxToolResultBytes += 2000
	newSnapshot, err := settings.NewSnapshot(newValues)
	if err != nil {
		t.Fatal(err)
	}

	var room *Room
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		room.mu.Lock()
		replacement := room.session
		replacement.generation++
		replacement.settings = newSnapshot
		room.session = replacement
		room.mu.Unlock()
		return responseWith(http.StatusOK, `{}`), nil
	})}
	room = testRoom(client)
	room.mu.Lock()
	room.session.settings = oldSnapshot
	room.mu.Unlock()

	ctx, served := connectorchat.WithOperationSettings(context.Background())
	if _, err := room.doOnSession(ctx, http.MethodGet, "/v1/project", nil, nil, &map[string]any{}); err != nil {
		t.Fatal(err)
	}
	got, err := served.Settings()
	if err != nil {
		t.Fatal(err)
	}
	if got.MaxToolResultBytes != oldValues.MaxToolResultBytes {
		t.Fatalf("render policy came from newer generation: got %d want %d", got.MaxToolResultBytes, oldValues.MaxToolResultBytes)
	}
}

func TestWakeMailboxReturnsSettingsFromServingAttempt(t *testing.T) {
	servedValues := settings.Defaults()
	servedValues.WakeInboxBytes = 1111
	servedSnapshot, _ := settings.NewSnapshot(servedValues)
	latestValues := settings.Defaults()
	latestValues.WakeInboxBytes = 2222
	latestSnapshot, _ := settings.NewSnapshot(latestValues)

	var room *Room
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Query().Get("observe") != "false" {
			t.Fatalf("wake request did not disable observation: %s", request.URL)
		}
		room.mu.Lock()
		replacement := room.session
		replacement.generation++
		replacement.settings = latestSnapshot
		room.session = replacement
		room.mu.Unlock()
		return responseWith(http.StatusOK, `{"messages":[],"notices":[],"has_more":false}`), nil
	})}
	room = testRoom(client)
	room.mu.Lock()
	room.session.settings = servedSnapshot
	room.mu.Unlock()

	_, policy, err := room.WakeMailbox(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if policy.WakeInboxBytes != servedValues.WakeInboxBytes {
		t.Fatalf("wake policy came from latest generation: got %d want %d", policy.WakeInboxBytes, servedValues.WakeInboxBytes)
	}
}
