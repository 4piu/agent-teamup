package localroom

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
)

func TestPendingWakeReportReplaysAfterRecoveryWithoutChangingIdentity(t *testing.T) {
	wire := roomtest.NewWire()
	wire.Set("room", http.MethodPost, "/v1/session/wake-reports", roomtest.Reply{Status: http.StatusServiceUnavailable, Body: `{"code":"server_stopping","message":"stopping"}`})
	room := testRoom(wire.Client("room"))
	room.options.ProjectRoot = t.TempDir()
	err := room.ReportWake(context.Background(), "wke_00000000000000000000000000", "failed", "native_refused")
	if err == nil {
		t.Fatal("failed report unexpectedly succeeded")
	}
	path := room.pendingWakeReportPath()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	wire.Set("room", http.MethodPost, "/v1/session/wake-reports", roomtest.Reply{Status: http.StatusOK, Body: `{"state":"recorded"}`})
	room.replayPendingWakeReport(context.Background())
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("pending report remains: %v", err)
	}
	requests := wire.Requests()
	if len(requests) != 2 || requests[0].Body != string(before) || requests[1].Body != string(before) {
		t.Fatalf("replay changed observation: %#v", requests)
	}
}
