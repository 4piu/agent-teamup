package localroom

import (
	"fmt"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func actorTestID(i int) string { return fmt.Sprintf("msg_%025d0", i) }

func TestPendingSeenFixed100PreservesDuplicateAgeAndCumulativeLoss(t *testing.T) {
	r := connectorchat.EmptyDeliveryRecord()
	for i := 0; i < 100; i++ {
		mergePendingSeen(&r, []string{actorTestID(i)})
	}
	mergePendingSeen(&r, []string{actorTestID(0)})
	if r.SeenPending[0] != actorTestID(0) || len(r.SeenPending) != 100 {
		t.Fatal(r.SeenPending)
	}
	mergePendingSeen(&r, []string{actorTestID(100)})
	if r.SeenPending[0] != actorTestID(1) || r.SeenDropped != 1 {
		t.Fatalf("state %+v", r)
	}
	mergePendingSeen(&r, []string{actorTestID(101), actorTestID(102)})
	if r.SeenPending[0] != actorTestID(3) || r.SeenDropped != 3 {
		t.Fatalf("state %+v", r)
	}
	if _, err := connectorchat.EncodeDeliveryRecord(r); err != nil {
		t.Fatal(err)
	}
}
