package localroom

import (
	"context"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
)

func TestLeaveRecordsActualServingSnapshot(t *testing.T) {
	room := testRoom(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return responseWith(http.StatusOK, `{"result":"dismissed","dismissal_id":"dsm_probe","member":{"id":"mem_00000000000000000000000004","membership":"dismissed","authority_epoch":2},"cleanup":{"state":"none"}}`), nil
	})})
	room.attachment.MemberID = "mem_00000000000000000000000004"
	ctx, resolve := connectorchat.BindOperationSettings(context.Background(), room)
	changed := settings.Defaults()
	changed.MaxToolResultBytes *= 2
	snapshot, _ := settings.NewSnapshot(changed)
	room.mu.Lock()
	room.session.settings = snapshot
	room.session.generation++
	room.mu.Unlock()
	if _, err := room.Leave(ctx, connectorchat.LeaveInput{IdempotencyKey: "leave-probe"}); err != nil {
		t.Fatal(err)
	}
	actual, err := resolve()
	if err != nil || actual.MaxToolResultBytes != changed.MaxToolResultBytes {
		t.Fatalf("leave rendered with stale snapshot: %+v, %v", actual, err)
	}
}
