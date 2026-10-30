package chat

import (
	"testing"

	"github.com/4piu/agent-teamup/internal/storage"
)

func TestSnapshotAndEventCursorUseAllocatorWatermark(t *testing.T) {
	room := newRoomFixture(t)
	before, err := room.repo.ReadDurableSnapshot(room.ctx, EventViewer{})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := room.store.BeginWrite(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	allocated, err := storage.AllocateProjectSequence(room.ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if allocated != before.ThroughSequence+1 {
		t.Fatalf("allocated=%d before=%d", allocated, before.ThroughSequence)
	}
	after, err := room.repo.ReadDurableSnapshot(room.ctx, EventViewer{})
	if err != nil || after.ThroughSequence != allocated {
		t.Fatalf("snapshot=%+v err=%v", after, err)
	}
	page, err := room.repo.ListPublicEvents(room.ctx, EventViewer{}, before.ThroughSequence, 100)
	if err != nil || len(page.Events) != 0 || page.ThroughSequence != allocated || page.HasMore {
		t.Fatalf("page=%+v err=%v", page, err)
	}
}
