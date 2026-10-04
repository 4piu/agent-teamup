package store

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestRetryPauseErrorCASPreservesFenceFailureAndReceipt(t *testing.T) {
	ctx := context.Background()
	state := testStore(t, testProjectID)
	worker := managed(t, state, "cmd_retry_pause_worker")
	request := MutationRequest{CommandID: "cmd_retry_pause", InputDigest: digest("retry-pause"), Operation: "controller.pause", BindingID: worker.ID, ExpectedRevision: worker.Revision}
	if _, _, _, err := state.ReservePause(ctx, request); err != nil {
		t.Fatal(err)
	}
	if _, err := state.SetPauseFenceExpectation(ctx, request.CommandID, 7); err != nil {
		t.Fatal(err)
	}
	pausing, err := state.ConfirmPauseFence(ctx, request.CommandID, 8)
	if err != nil {
		t.Fatal(err)
	}
	failed, err := state.MarkPauseError(ctx, pausing.ID, pausing.Revision, "state_unknown", "release temporarily failed")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.RetryPauseRelease(ctx, failed.ID, failed.Revision, 9); !errors.Is(err, ErrRevision) {
		t.Fatalf("different core fence accepted: %v", err)
	}
	results := make(chan error, 2)
	var group sync.WaitGroup
	for range 2 {
		group.Add(1)
		go func() {
			defer group.Done()
			_, err := state.RetryPauseRelease(ctx, failed.ID, failed.Revision, 8)
			results <- err
		}()
	}
	group.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else if !errors.Is(err, ErrRevision) {
			t.Fatal(err)
		}
	}
	if successes != 1 {
		t.Fatalf("successful concurrent repairs=%d", successes)
	}
	continued, err := state.Get(ctx, failed.ID)
	if err != nil || continued.PauseState != "pausing" || continued.PauseToken != failed.PauseToken || continued.PauseFenceRevision != 8 || continued.LastFailure == nil || continued.LastFailure.Code != "state_unknown" {
		t.Fatalf("repair lost error or fence: %+v err=%v", continued, err)
	}
	journal, _, err := state.Journal(ctx, request.CommandID)
	if err != nil || journal.Terminal != "succeeded" || journal.ResultingRevision != pausing.Revision {
		t.Fatalf("repair rewrote original receipt: %+v err=%v", journal, err)
	}
}
