package store

import (
	"context"
	"encoding/json"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestTerminalReceiptReturnsCommittedSnapshotAfterLaterObservation(t *testing.T) {
	for _, test := range []struct {
		name, operation, terminal string
	}{
		{"pause", "controller.pause", "succeeded"},
		{"resume", "controller.acquire", "succeeded"},
		{"stop_success", "controller.stop-task", "succeeded"},
		{"stop_failure", "controller.stop-task", "failed"},
		{"stop_unknown", "controller.stop-task", "outcome_unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			state := testStore(t, testProjectID)
			request, complete := receiptSnapshotFixture(t, state, test.operation, test.terminal)
			committed := make(chan string, 1)
			release := make(chan struct{})
			var releaseOnce sync.Once
			releaseCompletion := func() { releaseOnce.Do(func() { close(release) }) }
			state.afterReceiptCommit = func(commandID string) {
				committed <- commandID
				<-release
			}
			type completion struct {
				binding Binding
				err     error
			}
			result := make(chan completion, 1)
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				binding, err := complete(ctx)
				result <- completion{binding, err}
			}()
			t.Cleanup(func() {
				releaseCompletion()
				select {
				case <-finished:
				case <-time.After(5 * time.Second):
					t.Error("receipt completion did not exit")
				}
			})
			select {
			case commandID := <-committed:
				if commandID != request.CommandID {
					t.Fatalf("committed command = %q, want %q", commandID, request.CommandID)
				}
			case completion := <-result:
				t.Fatalf("completion returned before commit barrier: %+v", completion)
			case <-ctx.Done():
				t.Fatal("receipt did not reach commit barrier")
			}

			// Hold the completion after its commit while another native
			// observation advances the same binding. The receipt must still
			// describe its own transaction, including the cleared reservation.
			snapshot, err := state.Get(ctx, request.BindingID)
			if err != nil || snapshot.ActiveCommandID != "" {
				t.Fatalf("committed snapshot=%+v err=%v", snapshot, err)
			}
			journal, found, err := state.Journal(ctx, request.CommandID)
			if err != nil || !found || journal.Terminal != test.terminal || journal.ResultingRevision != snapshot.Revision {
				t.Fatalf("committed journal=%+v found=%t err=%v", journal, found, err)
			}
			if test.terminal == "succeeded" {
				projection, err := json.Marshal(snapshot.Projection())
				if err != nil || !jsonEquivalent(journal.Result, projection) {
					t.Fatalf("committed projection=%s journal=%s err=%v", projection, journal.Result, err)
				}
			}
			model, observedAt := "later-native-model", "2026-10-03T20:00:00Z"
			later, err := state.ReconcileLiveObservation(ctx, snapshot.ID, snapshot.Revision, "working", &Settings{Model: &model, ObservedAt: &observedAt})
			if err != nil || later.Revision != snapshot.Revision+1 || later.TurnState != "working" {
				t.Fatalf("later observation=%+v err=%v", later, err)
			}
			releaseCompletion()
			select {
			case completion := <-result:
				if completion.err != nil || !reflect.DeepEqual(completion.binding, snapshot) {
					t.Fatalf("receipt changed after another observation: got=%+v want=%+v err=%v", completion.binding, snapshot, completion.err)
				}
			case <-ctx.Done():
				t.Fatal("receipt did not return after commit barrier")
			}

			var replayed Binding
			var replayJournal Journal
			var replay bool
			switch test.operation {
			case "controller.pause":
				replayed, replayJournal, replay, err = state.ReservePause(ctx, request)
			case "controller.acquire":
				replayed, replayJournal, replay, err = state.Reserve(ctx, request)
			case "controller.stop-task":
				replayed, replayJournal, replay, err = state.ReserveStopTask(ctx, request)
			}
			if err != nil || !replay || replayed.Revision != later.Revision || !reflect.DeepEqual(replayJournal, journal) {
				t.Fatalf("replay changed receipt: binding=%+v journal=%+v want=%+v replay=%t err=%v", replayed, replayJournal, journal, replay, err)
			}
			pending, err := state.PendingReports(ctx, 100)
			if err != nil {
				t.Fatal(err)
			}
			// P3b B5: every core-command terminal, outcome_unknown included,
			// owes a durable ordinary tuple that carries the receipt's terminal.
			pendingFound := false
			for _, tuple := range pending {
				if tuple.CommandID == request.CommandID {
					pendingFound = true
					if tuple.Key != OrdinaryReportKey(request.CommandID) || tuple.Kind != "ordinary" || tuple.Body.Terminal != journal.Terminal ||
						tuple.Body.Code != journal.FailureCode || tuple.Body.Summary != journal.FailureSummary ||
						(len(journal.Result) != 0 && !jsonEquivalent(tuple.Body.Result, journal.Result)) {
						t.Fatalf("pending report changed receipt: got=%+v want=%+v", tuple, journal)
					}
				}
			}
			if !pendingFound {
				t.Fatalf("pending report missing for %s", test.terminal)
			}
		})
	}
}

func receiptSnapshotFixture(t *testing.T, state *Store, operation, terminal string) (MutationRequest, func(context.Context) (Binding, error)) {
	t.Helper()
	ctx := context.Background()
	worker := managed(t, state, "cmd_receipt_worker")
	pause := MutationRequest{
		CommandID: "cmd_receipt_pause", InputDigest: digest("receipt-pause"),
		BindingID: worker.ID, Operation: "controller.pause", ExpectedRevision: worker.Revision,
	}
	if _, _, _, err := state.ReservePause(ctx, pause); err != nil {
		t.Fatal(err)
	}
	if _, err := state.SetPauseFenceExpectation(ctx, pause.CommandID, 0); err != nil {
		t.Fatal(err)
	}
	if operation == "controller.pause" {
		return pause, func(ctx context.Context) (Binding, error) {
			return state.ConfirmPauseFence(ctx, pause.CommandID, 1)
		}
	}
	pausing, err := state.ConfirmPauseFence(ctx, pause.CommandID, 1)
	if err != nil {
		t.Fatal(err)
	}
	request := MutationRequest{
		CommandID: "cmd_receipt_action", InputDigest: digest("receipt-action"),
		BindingID: worker.ID, Operation: operation, ExpectedRevision: pausing.Revision,
	}
	if operation == "controller.acquire" {
		paused, err := state.FinishPauseRelease(ctx, worker.ID, pausing.Revision)
		if err != nil {
			t.Fatal(err)
		}
		request.ExpectedRevision = paused.Revision
		if _, _, _, err := state.Reserve(ctx, request); err != nil {
			t.Fatal(err)
		}
		if _, err := state.Complete(ctx, request.CommandID, "succeeded", Patch{}); err != nil {
			t.Fatal(err)
		}
		return request, func(ctx context.Context) (Binding, error) {
			return state.FinalizeResume(ctx, request.CommandID)
		}
	}
	if _, _, _, err := state.ReserveStopTask(ctx, request); err != nil {
		t.Fatal(err)
	}
	if err := state.PinStopTask(ctx, request.CommandID, "exact-receipt-turn"); err != nil {
		t.Fatal(err)
	}
	if err := state.MarkStopTaskSubmitted(ctx, request.CommandID); err != nil {
		t.Fatal(err)
	}
	return request, func(ctx context.Context) (Binding, error) {
		code, summary := "", ""
		if terminal != "succeeded" {
			code, summary = "state_unknown", "fixture terminal evidence"
		}
		return state.CompleteStopTask(ctx, request.CommandID, terminal, code, summary)
	}
}
