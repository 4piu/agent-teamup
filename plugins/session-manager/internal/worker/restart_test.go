package worker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

// Embed the seam so an unexpected call panics instead of silently succeeding.
type pendingApp struct {
	adapter.Adapter
	active                                   bool
	stops, stopped, reads, deletes, archives int
	model                                    string
	effort                                   *string
	err                                      error
}

func (a *pendingApp) ID() string { return "generic-app" }
func (a *pendingApp) Stop(context.Context, adapter.Subject) error {
	a.stops++
	if a.err != nil {
		return a.err
	}
	if a.active {
		a.active = false
		a.stopped++
	}
	return nil
}
func (a *pendingApp) ReadModel(context.Context, adapter.Subject) (string, *string, error) {
	a.reads++
	return a.model, a.effort, a.err
}
func (a *pendingApp) DeleteSession(context.Context, adapter.Subject) error {
	a.deletes++
	return a.err
}
func (a *pendingApp) ArchiveSession(context.Context, adapter.Subject) error {
	a.archives++
	return a.err
}

func pendingInput(step string) pendingEffectInput {
	return pendingEffectInput{
		Step:    journalStep{Step: step, Status: "pending"},
		Subject: adapter.Subject{Namespace: "claude", Value: "conversation"},
		Folder:  "/project", AppName: "Claude Code",
	}
}

func TestUnknownCreateEffectIsReportedWithoutRepeatingCreate(t *testing.T) {
	in := pendingInput("create_conversation")
	got, err := resolvePendingEffect(context.Background(), in, &pendingApp{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Action != pendingNotUndone || got.FailureText != "Couldn't undo: create_conversation (unknown_effect)." {
		t.Fatalf("resolution=%+v", got)
	}
	if got.NotUndone == nil || got.NotUndone.Step != "create_conversation" || got.NotUndone.Reason != "unknown_effect" || got.NotUndone.Detail != "The host restarted while creating a conversation in /project; one may have been left in Claude Code." {
		t.Fatalf("missing visible unknown effect: %+v", got)
	}
}

func TestPendingProcessEffectsStopBeforeTheyCanBeRetried(t *testing.T) {
	for _, step := range []string{"start_app", "stop_old", "stop_app"} {
		t.Run(step, func(t *testing.T) {
			app := &pendingApp{active: true}
			// Crash after Stop but before the actor persists this resolution.
			for crash := 0; crash < 2; crash++ {
				got, err := resolvePendingEffect(context.Background(), pendingInput(step), app)
				if err != nil || got.Action != pendingNotDone || app.active {
					t.Fatalf("resolution=%+v err=%v", got, err)
				}
			}
			if app.stops != 2 || app.stopped != 1 {
				t.Fatalf("calls=%d applied=%d", app.stops, app.stopped)
			}
			app.err = errors.New("cannot confirm process stopped")
			if _, err := resolvePendingEffect(context.Background(), pendingInput(step), app); !errors.Is(err, app.err) {
				t.Fatalf("stop error lost: %v", err)
			}
		})
	}
}

func TestPendingModelEffectUsesReadbackWithoutRepeatingTheSwitch(t *testing.T) {
	high, low := "high", "low"
	for _, step := range []string{"set_model", "read_back"} {
		for _, tc := range []struct {
			name, model    string
			actual, target *string
			done           bool
		}{
			{"matching pair", "new", &high, &high, true},
			{"matching null", "new", nil, nil, true},
			{"old model", "old", &high, &high, false},
			{"wrong effort", "new", &low, &high, false},
			{"unexpected effort", "new", &high, nil, false},
			{"missing effort", "new", nil, &high, false},
		} {
			t.Run(step+"/"+tc.name, func(t *testing.T) {
				in := pendingInput(step)
				in.Model = "new"
				in.Effort = tc.target
				app := &pendingApp{model: tc.model, effort: tc.actual}
				got, err := resolvePendingEffect(context.Background(), in, app)
				if err != nil || (got.Action == pendingDone) != tc.done || got.ModelConfirmed != tc.done || app.reads != 1 {
					t.Fatalf("resolution=%+v err=%v reads=%d", got, err, app.reads)
				}
			})
		}
	}
	app := &pendingApp{err: errors.New("transport")}
	if _, err := resolvePendingEffect(context.Background(), pendingInput("set_model"), app); !errors.Is(err, app.err) {
		t.Fatal(err)
	}
}

func TestPendingEffectsWithoutNativeCalls(t *testing.T) {
	for _, step := range []string{"reserve", "set_switch", "snapshot", "delete_record", "adopt", "await_join"} {
		got, err := resolvePendingEffect(context.Background(), pendingInput(step), nil)
		if err != nil || got.Action != pendingNotDone {
			t.Fatalf("%s: %+v %v", step, got, err)
		}
	}
	for _, step := range []string{"rebind", "report_running"} {
		got, err := resolvePendingEffect(context.Background(), pendingInput(step), nil)
		if err != nil || got.Action != pendingReplayReport {
			t.Fatalf("%s: %+v %v", step, got, err)
		}
	}
	for _, step := range []string{"compact", "abort"} {
		got, err := resolvePendingEffect(context.Background(), pendingInput(step), nil)
		if err != nil || got.Action != pendingNotDone || got.FailureText != "The host restarted during this command." {
			t.Fatalf("%s: %+v %v", step, got, err)
		}
	}
}

func TestPendingRemoveOptionReappliesOnlyTheChosenDisposition(t *testing.T) {
	for _, option := range []string{"keep", "archive", "delete"} {
		in := pendingInput("apply_option")
		in.RemoveOption = option
		app := &pendingApp{}
		for attempt := 0; attempt < 2; attempt++ {
			// Adapter idempotence includes the already-gone success on replay.
			got, err := resolvePendingEffect(context.Background(), in, app)
			if err != nil || got.Action != pendingDone {
				t.Fatalf("%s: %+v %v", option, got, err)
			}
		}
		if (option == "archive" && app.archives != 2) || (option == "delete" && app.deletes != 2) || (option == "keep" && app.archives+app.deletes != 0) {
			t.Fatalf("%s: %+v", option, app)
		}
	}
	in := pendingInput("apply_option")
	in.RemoveOption = "delete"
	app := &pendingApp{err: adapter.ErrUnsupported}
	if _, err := resolvePendingEffect(context.Background(), in, app); !errors.Is(err, adapter.ErrUnsupported) {
		t.Fatal(err)
	}
}

func TestPendingEffectRejectsInvalidInternalState(t *testing.T) {
	for _, step := range []string{"bogus", "apply_option"} {
		if _, err := resolvePendingEffect(context.Background(), pendingInput(step), nil); err == nil {
			t.Fatal("invalid input admitted")
		}
	}
	in := pendingInput("reserve")
	in.Step.Status = "done"
	if _, err := resolvePendingEffect(context.Background(), in, nil); err == nil || !strings.Contains(err.Error(), "pending") {
		t.Fatal(err)
	}
	if _, err := resolvePendingEffect(context.Background(), pendingInput("stop_app"), nil); err == nil {
		t.Fatal("missing adapter admitted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	app := &pendingApp{active: true}
	if _, err := resolvePendingEffect(ctx, pendingInput("stop_app"), app); !errors.Is(err, context.Canceled) || app.stops != 0 || !app.active {
		t.Fatalf("cancelled resolution changed the app: stops=%d active=%v err=%v", app.stops, app.active, err)
	}
}
