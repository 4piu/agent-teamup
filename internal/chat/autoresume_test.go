package chat

import (
	"testing"
	"time"
)

func TestLimitedReportHintAndDeadline(t *testing.T) {
	report := validWorkerReport()
	report.State, report.SubState = "limited", nil
	at := testEpoch.Add(time.Hour)
	report.ResumesAt = &at
	stored := &Worker{State: report.State, SubState: report.SubState, Reason: report.Reason, Model: report.Model, Effort: report.Effort, Limits: append([]RuntimeLimitWindow(nil), report.Limits...), ResumesAt: &at}
	if workerReportIsNew(stored, report) {
		t.Fatal("identical limited report changed hint")
	}
	report.Limits[0].ObservedAt = at
	report.Limits[0].Historical = true
	if workerReportIsNew(stored, report) {
		t.Fatal("observation age changed hint")
	}
	report.Limits[0].UsedPercent++
	if !workerReportIsNew(stored, report) {
		t.Fatal("usage did not change hint")
	}
	report.Limits = append([]RuntimeLimitWindow(nil), stored.Limits...)
	next := at.Add(time.Second)
	report.ResumesAt = &next
	if !workerReportIsNew(stored, report) {
		t.Fatal("resume deadline did not change hint")
	}
	if got := deadlineReason(Member{Worker: stored}); got != "limit reached, resumes "+at.UTC().Format(time.RFC3339) {
		t.Fatal(got)
	}
}
