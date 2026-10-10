package opencode

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

func shortStartProbe(t *testing.T) {
	t.Helper()
	original := startProbeInterval
	startProbeInterval = func() time.Duration { return time.Millisecond }
	t.Cleanup(func() { startProbeInterval = original })
}

// A bridge started while the room is down keeps waiting passively and
// attaches once the room comes back; it never starts the server.
func TestOwnerStartWaitsForRunningServer(t *testing.T) {
	shortStartProbe(t)
	owner, fixture := newOwnerFixture(t, true)
	passive := []bool{}
	fixture.buildHook = func(setup context.Context, attempt int) error {
		passive = append(passive, connectorchat.IsPassive(setup))
		if attempt <= 2 {
			return fmt.Errorf("probe: %w", runtimecore.ErrNotRunning)
		}
		return nil
	}
	owner.start()
	deadline := time.Now().Add(5 * time.Second)
	for {
		owner.mu.Lock()
		active := owner.active
		owner.mu.Unlock()
		if active != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the owner did not attach once the room came back")
		}
		time.Sleep(5 * time.Millisecond)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.builds != 3 {
		t.Fatalf("builds = %d, want 3", fixture.builds)
	}
	for index, value := range passive {
		if !value {
			t.Fatalf("startup attempt %d was a use", index)
		}
	}
}

// A refusal ends the startup wait: only an explicit join changes it.
func TestOwnerStartStopsOnRefusal(t *testing.T) {
	shortStartProbe(t)
	owner, fixture := newOwnerFixture(t, false)
	owner.start()
	time.Sleep(50 * time.Millisecond)
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.builds != 1 {
		t.Fatalf("a refused startup was retried: builds = %d", fixture.builds)
	}
}
