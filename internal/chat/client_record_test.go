package chat

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"testing"
)

func TestClientRecordRawCASAndDismissalRollback(t *testing.T) {
	room := newRoomFixture(t)
	a := mustAttachAgent(t, room, "record")
	initial, err := room.repo.GetClientRecord(room.ctx, a.Member.ID)
	if err != nil || initial.Revision != 0 || len(initial.Body) != 0 {
		t.Fatalf("initial=%+v %v", initial, err)
	}
	body := []byte(" { \"z\":2, \"a\":true }\n")
	first, err := room.repo.CompareAndSetClientRecord(room.ctx, a.Member.ID, 0, body)
	if err != nil || first.Revision != 1 {
		t.Fatalf("first=%+v %v", first, err)
	}
	const n = 8
	out := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			record, e := room.repo.CompareAndSetClientRecord(room.ctx, a.Member.ID, 1, []byte(fmt.Sprintf(`{"winner":%d}`, i)))
			if e != nil && record.Revision != 2 {
				out <- fmt.Errorf("conflict revision=%d: %w", record.Revision, e)
				return
			}
			out <- e
		}(i)
	}
	wg.Wait()
	close(out)
	winners := 0
	for e := range out {
		if e == nil {
			winners++
		} else if !errors.Is(e, ErrStaleRevision) {
			t.Fatal(e)
		}
	}
	if winners != 1 {
		t.Fatalf("winners=%d", winners)
	}
	before, err := room.repo.GetClientRecord(room.ctx, a.Member.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = room.repo.CompareAndSetClientRecord(room.ctx, a.Member.ID, 0, body); !errors.Is(err, ErrStaleRevision) {
		t.Fatal(err)
	}
	after, _ := room.repo.GetClientRecord(room.ctx, a.Member.ID)
	if !bytes.Equal(before.Body, after.Body) || before.Revision != after.Revision {
		t.Fatal("stale write changed record")
	}
	room.repo.cutoffFault = func(step string) error {
		if step == "sessions" {
			return errors.New("cutoff failure")
		}
		return nil
	}
	_, err = room.repo.DismissMember(room.ctx, room.actor, DismissRequest{Confirm: true, MemberID: a.Member.ID, ExpectedRevision: a.Member.Revision, IdempotencyKey: "record-dismiss"})
	if err == nil {
		t.Fatal("fault not reached")
	}
	after, err = room.repo.GetClientRecord(room.ctx, a.Member.ID)
	if err != nil || !bytes.Equal(before.Body, after.Body) {
		t.Fatalf("cutoff did not roll back: %+v %v", after, err)
	}
	room.repo.cutoffFault = nil
	_, err = room.repo.DismissMember(room.ctx, room.actor, DismissRequest{Confirm: true, MemberID: a.Member.ID, ExpectedRevision: a.Member.Revision, IdempotencyKey: "record-dismiss-ok"})
	if err != nil {
		t.Fatal(err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM client_records", 0)
}
