package localroom

import (
	"context"
	"errors"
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
	if _, err := room.doOnSession(ctx, http.MethodGet, "/v1/project", nil, nil, &map[string]any{}); !errors.Is(err, errSessionRetired) {
		t.Fatalf("old response=%v", err)
	}
	if _, err := served.Settings(); err == nil {
		t.Fatal("retired response recorded operation settings")
	}

}
