package chat

import (
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/settings"
)

func TestRepositorySettingsAreValidatedCopiedAndInert(t *testing.T) {
	defaultRoom := newRoomFixture(t)
	if defaultRoom.repo.Settings() != settings.Defaults() {
		t.Fatal("missing default settings")
	}
	selected := settings.Defaults()
	selected.WatchInlineObservationMS = 100
	room := newRoomFixtureWithConfig(t, Config{Settings: &selected})
	want := selected
	selected.WatchInlineObservationMS = 200
	got := room.repo.Settings()
	got.OperationQueueCapacity = 2
	if room.repo.Settings() != want {
		t.Fatal("repository settings alias mutable caller/reader memory")
	}
	if room.repo.SendWaitTimeout() != 20*time.Second {
		t.Fatal("inert watch setting changed existing send wait")
	}
	invalid := settings.Defaults()
	invalid.JobsRunningPerRoom = 1
	if repo, err := New(room.ctx, room.store, room.sessions, Config{Settings: &invalid}); err == nil || repo != nil {
		t.Fatalf("invalid settings accepted: %v", err)
	}
}
