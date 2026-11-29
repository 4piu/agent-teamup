package teamuptest

import (
	"encoding/json"
	"testing"

	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// CheckWorkerReportLimits sends an adapter's observations through the host's
// report mapping and the room's WorkerReport admission validator.
func CheckWorkerReportLimits(t *testing.T, adapterID string, windows []adapter.LimitWindow) {
	t.Helper()
	report, err := json.Marshal(teamup.WorkerReport{
		Adapter: adapterID, State: "running", SubState: new("idle"),
		Limits: teamup.ReportLimitWindows(windows),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := httpapi.ValidateWorkerDocument(report, "WorkerReport"); err != nil {
		t.Errorf("room rejected %s worker report: %v", adapterID, err)
	}
}
