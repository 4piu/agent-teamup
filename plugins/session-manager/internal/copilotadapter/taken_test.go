package copilotadapter

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func startedAdapter(t *testing.T, hold bool) (*Adapter, <-chan adapter.Event, adapter.Subject) {
	t.Helper()
	project := copilotToolsProject(t)
	a := &Adapter{Project: project, Executable: "/fake", Launch: helperLauncher(t, hold, filepath.Join(project, "log"))}
	subject := adapter.Subject{Namespace: "copilot", Value: ownedID}
	events, err := a.Start(context.Background(), adapter.Launch{Subject: subject, Folder: project})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Stop(context.Background(), subject) })
	takeEvent(t, events, adapter.Idle)
	return a, events, subject
}

// The first update after the prompt is Copilot's sign that the turn began.
// The turn is still running when the adapter reports it.
func TestFirstUpdateAfterThePromptReportsTheLandingTaken(t *testing.T) {
	t.Setenv("COPILOT_ADAPTER_FIXTURE_UPDATE", "1")
	a, events, _ := startedAdapter(t, true)
	if err := a.Land(context.Background(), "request-1", "hello"); err != nil {
		t.Fatal(err)
	}
	takeEvent(t, events, adapter.Busy)
	select {
	case e := <-events:
		if e.Kind != adapter.Taken || e.RequestID != "request-1" {
			t.Fatalf("%+v", e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no take-in event while the turn runs")
	}
}

// A turn that ends cleanly was taken, even if Copilot sent no update first.
func TestACompletedTurnWithoutAnUpdateIsTakenBeforeItIsIdle(t *testing.T) {
	a, events, _ := startedAdapter(t, false)
	if err := a.Land(context.Background(), "request-1", "hello"); err != nil {
		t.Fatal(err)
	}
	takeEvent(t, events, adapter.Busy)
	takeEvent(t, events, adapter.Taken)
	takeEvent(t, events, adapter.Idle)
}

// Any stop reason ends the landing's turn: Copilot answered it, so the
// message is taken.
func TestATurnThatEndsWithAnyStopReasonIsTaken(t *testing.T) {
	for _, stop := range []string{"cancelled", "refusal", "max_tokens", "max_turn_requests"} {
		t.Run(stop, func(t *testing.T) {
			t.Setenv("COPILOT_ADAPTER_FIXTURE_STOP", stop)
			a, events, _ := startedAdapter(t, false)
			if err := a.Land(context.Background(), "request-1", "hello"); err != nil {
				t.Fatal(err)
			}
			takeEvent(t, events, adapter.Busy)
			takeEvent(t, events, adapter.Taken)
			takeEvent(t, events, adapter.Idle)
		})
	}
}
