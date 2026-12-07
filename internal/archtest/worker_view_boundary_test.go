package archtest

import (
	"strings"
	"testing"
)

const workerviewBusyHelper = `func workerRunningBusy(w *Worker) bool { return w != nil && w.State == "running" && w.SubState != nil && *w.SubState == "busy" }`

func TestWorkerViewBusyBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, path, source string
		bad                bool
	}{
		{"exact helper", "../chat/workerview.go", workerviewBusyHelper, false},
		{"activity caller", "../chat/workerview.go", `func (r *Repository) PutWorkerActivity(w *Worker) { if !workerRunningBusy(w) { return } }`, false},
		{"clear caller", "../chat/live.go", `func (hub *liveHub) replaceMemberWithPublication(m Member) { if !workerRunningBusy(m.Worker) { return } }`, false},
		{"third caller", "../chat/workerview.go", `func third(w *Worker) { if workerRunningBusy(w) {} }`, true},
		{"caller in another file", "../chat/other.go", `func (r *Repository) PutWorkerActivity(w *Worker) { if workerRunningBusy(w) {} }`, true},
		{"different receiver", "../chat/workerview.go", `func (r *Other) PutWorkerActivity(w *Worker) { if workerRunningBusy(w) {} }`, true},
		{"another literal", "../chat/workerview.go", strings.Replace(workerviewBusyHelper, `"busy"`, `"idle"`, 1), true},
		{"non equality", "../chat/workerview.go", strings.Replace(workerviewBusyHelper, `w.State ==`, `w.State !=`, 1), true},
		{"extra statement", "../chat/workerview.go", strings.Replace(workerviewBusyHelper, `{ return`, `{ audit(); return`, 1), true},
		{"wrong file helper", "../chat/live.go", workerviewBusyHelper, true},
		{"activity direct comparison", "../chat/workerview.go", `func (r *Repository) PutWorkerActivity(w *Worker) { if w.State == "running" {} }`, true},
		{"clear direct comparison", "../chat/live.go", `func (hub *liveHub) replaceMemberWithPublication(m Member) { if m.Worker.State == "running" {} }`, true},
		{"activity computed comparison", "../chat/workerview.go", `func (r *Repository) PutWorkerActivity(w *Worker) { _ = w.State == "running" }`, true},
		{"clear substate comparison", "../chat/live.go", `func (hub *liveHub) replaceMemberWithPublication(m Member) { if *m.Worker.SubState == "busy" {} }`, true},
		{"third substate busy test", "../chat/workerview.go", `func third(w *Worker) { if w.SubState != nil && *w.SubState == "busy" {} }`, true},
		{"member substate busy test", "../chat/members.go", `func (r *Repository) x(m Member) bool { return m.Worker.SubState != nil && *m.Worker.SubState == "busy" }`, true},
		{"alias bypass", "../chat/workerview.go", `func third(w *Worker) { busy := workerRunningBusy; if busy(w) {} }`, true},
		{"package alias", "../chat/workerview.go", `var busy = workerRunningBusy`, true},
	} {
		t.Run(tc.name, func(t *testing.T) { assertWorkerStructureGuard(t, tc.path, "package chat; "+tc.source, tc.bad) })
	}
}
