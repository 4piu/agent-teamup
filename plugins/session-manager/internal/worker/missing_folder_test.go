package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestMissingFolderStopsRecoveryBeforeAppChecks(t *testing.T) {
	for _, tc := range []struct{ name, model string }{
		{"app updated", "old"},
		{"app updated and model removed", "new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			folder := t.TempDir()
			w := sampleWorker()
			w.Folder, w.AppVersion, w.Model = folder, stringPtr("1.5.23"), stringPtr("old")
			w.RunSwitch, w.State = "run", "recovering"
			w.RecoveringSinceUS = int64ptr(time.Unix(1, 0).UnixMicro())

			app := &appUpdateTestAdapter{version: "1.5.24", models: []adapter.ModelChoice{{Model: tc.model}}}
			attempts := 0
			a, _, _, logs := appUpdateActor(t, w, app, func(WorkerRecord) error {
				attempts++
				return errors.New("native launch failed")
			})
			if err := os.Remove(folder); err != nil {
				t.Fatal(err)
			}
			got := mustEvent(t, a, ActorEvent{RecoveryTick: true}).Worker
			wantReason := "The folder " + folder + " no longer exists. Put it back, then press Start, or remove this agent."
			if got.State != "needs_you" || value(got.Reason) != wantReason || got.RecoveringSinceUS != nil || got.LaunchNonce != nil {
				t.Errorf("after recovery: state=%s reason=%q recovery=%v nonce=%v", got.State, value(got.Reason), got.RecoveringSinceUS, got.LaunchNonce)
			}
			mustEvent(t, a, ActorEvent{RecoveryTick: true})
			if attempts != 0 || app.versionReads != 0 || app.capabilityReads != 0 {
				t.Errorf("start attempts=%d, version reads=%d, model reads=%d, want all zero", attempts, app.versionReads, app.capabilityReads)
			}
			wantLogs := []string{"worker member: start failed: folder_missing: " + folder}
			if !slices.Equal(*logs, wantLogs) {
				t.Errorf("logs=%q, want %q", *logs, wantLogs)
			}
			room := a.room.(*actorRoom)
			for _, report := range room.reports {
				if report.State == "recovering" {
					t.Errorf("published a recovery warning: %s", value(report.Reason))
				}
			}
		})
	}
}

func TestMissingFolderStartAfterRestoringDirectory(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "agent folder")
	w := sampleWorker()
	w.Folder = folder
	attempts := 0
	a, _, _, _ := appUpdateActor(t, w, &appUpdateTestAdapter{}, func(w WorkerRecord) error {
		attempts++
		_, err := os.Stat(w.Folder)
		return err
	})
	first := mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("start-missing", "start"))}).Worker
	second := mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("start-still-missing", "start"))}).Worker
	if first.State != "needs_you" || second.State != "needs_you" || value(first.Reason) != value(second.Reason) || attempts != 0 {
		t.Errorf("before restoration: states=%s/%s reasons=%q/%q starts=%d", first.State, second.State, value(first.Reason), value(second.Reason), attempts)
	}
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("start-restored", "start"))})
	got := mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}}).Worker
	if got.State != "running" || got.Reason != nil || attempts != 1 {
		t.Errorf("after restoration: state=%s reason=%q starts=%d, want running with one start", got.State, value(got.Reason), attempts)
	}
}

func TestMissingFolderRejectsRegularFile(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(folder, nil, 0600); err != nil {
		t.Fatal(err)
	}
	w := sampleWorker()
	w.Folder = folder
	attempts := 0
	a, _, _, logs := appUpdateActor(t, w, &appUpdateTestAdapter{}, func(WorkerRecord) error {
		attempts++
		return nil
	})
	got := mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("start-file", "start"))}).Worker
	wantReason := "The folder " + folder + " no longer exists. Put it back, then press Start, or remove this agent."
	wantLogs := []string{"worker member: start failed: folder_missing: " + folder}
	if got.State != "needs_you" || value(got.Reason) != wantReason || got.LaunchNonce != nil || attempts != 0 || !slices.Equal(*logs, wantLogs) {
		t.Errorf("state=%s reason=%q nonce=%v starts=%d logs=%q", got.State, value(got.Reason), got.LaunchNonce, attempts, *logs)
	}
}

type folderRemovingApp struct {
	*actorApp
	createErr error
}

func (app *folderRemovingApp) Create(ctx context.Context, folder string, template map[string]json.RawMessage, model string, effort adapter.Effort) (adapter.Subject, error) {
	if err := os.Remove(folder); err != nil {
		return adapter.Subject{}, err
	}
	if app.createErr != nil {
		return adapter.Subject{}, app.createErr
	}
	return app.actorApp.Create(ctx, folder, template, model, effort)
}

func TestMissingFolderRollsBackProvisionalCreate(t *testing.T) {
	ctx := context.Background()
	w := sampleWorker()
	w.Folder = t.TempDir()
	a, store, app, room := actorFixture(t, w)
	a.app = &folderRemovingApp{actorApp: app}
	starts := 0
	a.options.StartApp = func(_ context.Context, w WorkerRecord) (string, error) {
		starts++
		_, err := os.Stat(w.Folder)
		return "nonce", err
	}
	mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("create", "create"))})
	outcome, err := store.loadOutcome(ctx, "create")
	want := "The folder " + w.Folder + " doesn't exist on the machine that runs this agent."
	if err != nil || outcome.Outcome != "failed" || outcome.Text != want || starts != 0 {
		t.Errorf("outcome=%+v err=%v starts=%d, want failed with %q and no start", outcome, err, starts, want)
	}
	if _, err := store.loadWorker(ctx, w.MemberID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("provisional record remains: %v", err)
	}
	for _, report := range room.reports {
		if report.State == "needs_you" {
			t.Error("reported needs_you for a provisional worker")
		}
	}
}

func TestMissingFolderSettlesClearUndo(t *testing.T) {
	w := sampleWorker()
	w.Folder = t.TempDir()
	w.RunSwitch, w.State, w.SubState = "run", "running", stringPtr("idle")
	w.SubjectNamespace, w.SubjectValue = stringPtr("claude"), stringPtr("previous")
	a, store, app, _ := actorFixture(t, w)
	a.app = &folderRemovingApp{actorApp: app, createErr: plainError("Couldn't create a conversation.")}
	starts, waits := 0, 0
	a.options.Wait = func(context.Context, time.Duration) error { waits++; return nil }
	a.options.StartApp = func(_ context.Context, w WorkerRecord) (string, error) {
		starts++
		_, err := os.Stat(w.Folder)
		return "nonce", err
	}
	got := mustEvent(t, a, ActorEvent{Command: ptrCommand(cmd("clear", "clear"))}).Worker
	wantReason := "The folder " + w.Folder + " no longer exists. Put it back, then press Start, or remove this agent."
	if got.State != "needs_you" || value(got.Reason) != wantReason || value(got.SubjectValue) != "previous" || got.LaunchNonce != nil || starts != 0 || waits != 1 {
		t.Errorf("worker=%+v reason=%q starts=%d undo attempts=%d", got, value(got.Reason), starts, waits)
	}
	outcome, err := store.loadOutcome(context.Background(), "clear")
	const suffix = "Couldn't undo: restarting the previous conversation (its folder no longer exists)."
	if err != nil || outcome.Outcome != "failed" || !strings.HasSuffix(outcome.Text, suffix) {
		t.Errorf("outcome=%+v err=%v, want failed with suffix %q", outcome, err, suffix)
	}
	var result struct {
		NotUndone []notUndoneStep `json:"not_undone"`
	}
	if err := json.Unmarshal(outcome.Result, &result); err != nil {
		t.Fatal(err)
	}
	want := []notUndoneStep{{Step: "stop_old", Reason: "folder_missing", Detail: w.Folder}}
	if !slices.Equal(result.NotUndone, want) {
		t.Errorf("not_undone=%+v, want %+v", result.NotUndone, want)
	}
}
