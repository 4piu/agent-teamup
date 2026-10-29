package worker

import (
	"encoding/json"
	"testing"
)

func TestR46EveryWorkerReportCarriesItsStoredAdapter(t *testing.T) {
	for _, state := range []string{"starting", "running", "recovering", "stopped", "needs_you"} {
		a := Actor{worker: WorkerRecord{Adapter: "claude-stream-json", State: state}}
		raw, err := json.Marshal(a.workerReport())
		if err != nil {
			t.Fatal(err)
		}
		var report map[string]any
		if err := json.Unmarshal(raw, &report); err != nil {
			t.Fatal(err)
		}
		if report["adapter"] != "claude-stream-json" {
			t.Fatalf("%s report has no stored adapter: %s", state, raw)
		}
	}
}
