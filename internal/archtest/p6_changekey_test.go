package archtest

import "testing"

// The P6 guard allows exactly one thing beyond display: comparing the opaque
// change keys that decide whether a report appends worker.state (room.md R-1).
// The keys are built from the fields by workerReportKey and compared for
// equality only; any other comparison of a worker's state stays a violation.
func TestP6ChangeKeyComparisonAllowance(t *testing.T) {
	cases := []struct {
		name, source string
		bad          bool
	}{
		{"change keys compared for equality", "package chat; func workerReportIsNew(stored *Worker, report WorkerReport) bool { return stored == nil || report.Rebind != nil || storedWorkerKey(stored) != incomingWorkerKey(report) }\nfunc storedWorkerKey(w *Worker) string { return workerReportKey(w.State, w.SubState, w.Reason, w.Model, w.Effort, w.Quota) }\nfunc incomingWorkerKey(r WorkerReport) string { return workerReportKey(r.State, r.SubState, r.Reason, r.Model, r.Effort, r.Quota) }", false},
		{"stored state compared to a value", "package chat; func workerReportIsNew(stored *Worker, report WorkerReport) bool { return stored.State != `running` }", true},
		{"stored state decides an if", "package chat; func storedWorkerKey(w *Worker) string { if w.State == `running` { return `` }; return `x` }", true},
		{"key content decides", "package chat; func f(r WorkerReport) bool { return incomingWorkerKey(r)[2:9] == `running` }", true},
		{"key content searched", "package chat; func f(r WorkerReport) bool { return strings.Contains(incomingWorkerKey(r), `running`) }", true},
		{"key compared to a literal", "package chat; func f(r WorkerReport) bool { return incomingWorkerKey(r) == `x` }", true},
		{"state compared in a report path", "package chat; func f(m Member, other string) bool { return m.Worker.State == other }", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bad, err := p6StructuralViolations("other.go", tc.source)
			if err != nil {
				t.Fatal(err)
			}
			if (len(bad) > 0) != tc.bad {
				t.Fatalf("violations = %v; want bad=%v", bad, tc.bad)
			}
		})
	}
}
