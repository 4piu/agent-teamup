package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/activity"
)

// TestWorkHoldAcquisitionIDFixture pins the shared canonical encoding of an
// acquisition ID, which contains a '/'.
func TestWorkHoldAcquisitionIDFixture(t *testing.T) {
	sum := sha256.Sum256([]byte("cmd_process_acquire/7"))
	id := "acq:" + hex.EncodeToString(sum[:])
	if !workHoldIDPattern.MatchString(id) {
		t.Fatalf("canonical acquisition id %s does not match", id)
	}
	for _, bad := range []string{"acq:cmd_process_acquire/7", "bind:abc", "res:abc", "acq:" + hex.EncodeToString(sum[:])[:63], "probe:a/b", ""} {
		if workHoldIDPattern.MatchString(bad) {
			t.Errorf("%q matched", bad)
		}
	}
}

func TestWorkHoldOpenReleaseTombstone(t *testing.T) {
	fixture, _, bootstrap := newServiceCommandFixture(t)
	ctx := context.Background()
	repository, handle, service := fixture.repository, bootstrap.Issued.Handle, bootstrap.ServiceID
	opened, created, err := repository.PutWorkHold(ctx, handle, service, "launch:attempt-1")
	if err != nil || !created || opened.ReleasedAt != nil {
		t.Fatalf("open = %+v created=%v err=%v", opened, created, err)
	}
	again, created, err := repository.PutWorkHold(ctx, handle, service, "launch:attempt-1")
	if err != nil || created || !again.CreatedAt.Equal(opened.CreatedAt) {
		t.Fatalf("idempotent open = %+v created=%v err=%v", again, created, err)
	}
	released, err := repository.DeleteWorkHold(ctx, handle, service, "launch:attempt-1")
	if err != nil || released.ReleasedAt == nil {
		t.Fatalf("release = %+v err=%v", released, err)
	}
	if again, err := repository.DeleteWorkHold(ctx, handle, service, "launch:attempt-1"); err != nil || !again.ReleasedAt.Equal(*released.ReleasedAt) {
		t.Fatalf("idempotent release = %+v err=%v", again, err)
	}
	if _, _, err := repository.PutWorkHold(ctx, handle, service, "launch:attempt-1"); !errors.Is(err, ErrWorkHoldReleased) {
		t.Fatalf("reopen after release = %v", err)
	}
	// A DELETE that arrives before its PUT leaves a tombstone.
	if tombstone, err := repository.DeleteWorkHold(ctx, handle, service, "probe:late"); err != nil || tombstone.ReleasedAt == nil {
		t.Fatalf("tombstone = %+v err=%v", tombstone, err)
	}
	if _, _, err := repository.PutWorkHold(ctx, handle, service, "probe:late"); !errors.Is(err, ErrWorkHoldReleased) {
		t.Fatalf("delayed PUT after tombstone = %v", err)
	}
	// Two episodes: releasing one leaves the other open.
	for _, id := range []string{"res:cmd_a", "res:cmd_b"} {
		if _, _, err := repository.PutWorkHold(ctx, handle, service, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repository.DeleteWorkHold(ctx, handle, service, "res:cmd_a"); err != nil {
		t.Fatal(err)
	}
	page, err := repository.ListWorkHolds(ctx, handle, service, 0, "")
	if err != nil || len(page.Holds) != 1 || page.Holds[0].HoldID != "res:cmd_b" || page.NextCursor != "" {
		t.Fatalf("open holds = %+v err=%v", page, err)
	}
}

func TestWorkHoldRejectsOtherServiceAndBadInput(t *testing.T) {
	fixture, _, bootstrap := newServiceCommandFixture(t)
	ctx := context.Background()
	repository, handle := fixture.repository, bootstrap.Issued.Handle
	if _, _, err := repository.PutWorkHold(ctx, handle, "svc_someone_else", "res:cmd_x"); !errors.Is(err, ErrEnablementForbidden) {
		t.Fatalf("other service = %v", err)
	}
	if _, _, err := repository.PutWorkHold(ctx, handle, bootstrap.ServiceID, "bind:x"); !errors.Is(err, ErrWorkHoldInvalid) {
		t.Fatalf("bad id = %v", err)
	}
	for _, limit := range []int{-1, 501} {
		if _, err := repository.ListWorkHolds(ctx, handle, bootstrap.ServiceID, limit, ""); !errors.Is(err, ErrWorkHoldInvalid) {
			t.Fatalf("limit %d = %v", limit, err)
		}
	}
	if _, err := repository.ListWorkHolds(ctx, handle, bootstrap.ServiceID, 10, "!!"); !errors.Is(err, ErrWorkHoldInvalid) {
		t.Fatalf("bad cursor = %v", err)
	}
}

func TestWorkHoldListPagesAreCompleteAtNull(t *testing.T) {
	fixture, _, bootstrap := newServiceCommandFixture(t)
	ctx := context.Background()
	repository, handle, service := fixture.repository, bootstrap.Issued.Handle, bootstrap.ServiceID
	want := map[string]bool{}
	for i := 0; i < 7; i++ {
		id := fmt.Sprintf("launch:attempt-%02d", i)
		want[id] = true
		if _, _, err := repository.PutWorkHold(ctx, handle, service, id); err != nil {
			t.Fatal(err)
		}
	}
	seen, cursor, pages := map[string]bool{}, "", 0
	for {
		page, err := repository.ListWorkHolds(ctx, handle, service, 3, cursor)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, hold := range page.Holds {
			if seen[hold.HoldID] {
				t.Fatalf("duplicate %s", hold.HoldID)
			}
			seen[hold.HoldID] = true
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if pages != 3 || len(seen) != len(want) {
		t.Fatalf("pages=%d seen=%v", pages, seen)
	}
}

func TestHoldCreatorsReserveThroughGate(t *testing.T) {
	fixture, _, bootstrap := newServiceCommandFixture(t)
	ctx := context.Background()
	gate := activity.New(activity.Config{StartupGrace: time.Millisecond, IdleTimeout: time.Millisecond, Recheck: time.Millisecond})
	gate.SetReady()
	fixture.repository.gate = gate
	time.Sleep(2 * time.Millisecond)
	closing, ok := gate.TryClose()
	if !ok || !closing.Decide(activity.HoldCounts{}, nil) {
		t.Fatal("gate did not drain")
	}
	if _, _, err := fixture.repository.PutWorkHold(ctx, bootstrap.Issued.Handle, bootstrap.ServiceID, "res:cmd_after"); !errors.Is(err, ErrEnablementDraining) {
		t.Fatalf("work hold after drain = %v", err)
	}
	if _, err := fixture.repository.ClaimServiceCommand(ctx, bootstrap.Issued.Handle); !errors.Is(err, ErrEnablementDraining) {
		t.Fatalf("claim after drain = %v", err)
	}
}

func TestHoldCreatorWaitsWhileClosing(t *testing.T) {
	fixture, _, bootstrap := newServiceCommandFixture(t)
	ctx := context.Background()
	gate := activity.New(activity.Config{StartupGrace: time.Millisecond, IdleTimeout: time.Millisecond, Recheck: time.Millisecond})
	gate.SetReady()
	fixture.repository.gate = gate
	time.Sleep(2 * time.Millisecond)
	closing, _ := gate.TryClose()
	done := make(chan error, 1)
	go func() {
		_, _, err := fixture.repository.PutWorkHold(ctx, bootstrap.Issued.Handle, bootstrap.ServiceID, "res:cmd_waiting")
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("PUT committed while closing: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	closing.Decide(activity.HoldCounts{ManagerWork: 1}, nil)
	if err := <-done; err != nil {
		t.Fatalf("PUT after reopen = %v", err)
	}
}
