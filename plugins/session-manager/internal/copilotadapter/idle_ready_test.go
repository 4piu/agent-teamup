package copilotadapter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

// TestIdleMeansNextLandIsAdmitted checks that after AbortTurn, a Land
// either answers "Copilot is busy." or succeeds, never the controller's unresolved-task
// refusal, and a Land that succeeds is preceded by the Idle event. COPILOT_IDLE_ADMISSION_CYCLES sets
// the cycles (default 200; the card's gate runs 20000 under -race).
func TestIdleMeansNextLandIsAdmitted(t *testing.T) {
	// The cycle test cares about admission, not the log: don't spend the settle wait on every cycle.
	defer func(d time.Duration) { logSettle = d }(logSettle)
	logSettle = 0
	cycles := 200
	if v := os.Getenv("COPILOT_IDLE_ADMISSION_CYCLES"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("COPILOT_IDLE_ADMISSION_CYCLES=%q", v)
		}
		cycles = n
	}
	project := copilotToolsProject(t)
	a := &Adapter{Project: project, Executable: "/fake", Launch: helperLauncher(t, true, filepath.Join(project, "acp.jsonl"))}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	subject := adapter.Subject{Namespace: "copilot", Value: ownedID}
	events, err := a.Start(ctx, adapter.Launch{Subject: subject, Folder: project})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), subject)
	takeEvent(t, events, adapter.Idle)
	if err := a.Land(ctx, "r", "turn 1"); err != nil {
		t.Fatal(err)
	}
	takeEvent(t, events, adapter.Busy)
	for i := 1; i <= cycles; i++ {
		// The prompt must be on the wire before it can be cancelled.
		time.Sleep(time.Millisecond)
		if err := a.AbortTurn(ctx, subject); err != nil {
			t.Fatalf("abort cycle %d: %v", i, err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			err := a.Land(ctx, "r", fmt.Sprint("turn ", i+1))
			if err == nil {
				break
			}
			if err.Error() != "Copilot is busy." {
				t.Fatalf("cycle %d: Land refused with %v", i, err)
			}
			if time.Now().After(deadline) {
				t.Fatalf("cycle %d: never became ready", i)
			}
			runtime.Gosched()
		}
		takeEvent(t, events, adapter.Taken)
		takeEvent(t, events, adapter.Idle)
		takeEvent(t, events, adapter.Busy)
	}
}
