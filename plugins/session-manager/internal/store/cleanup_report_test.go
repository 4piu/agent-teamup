package store

import (
	"context"
	"encoding/json"
	"testing"
)

// A delete requested for a conversation with no exact store scope is journaled
// as a final, not-performed request that owns nothing and fences nothing, and
// the report builder renders it as a native item of the requested action.
func TestUnscopedDeleteRequestIsAFinalNonFencingItem(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b, _, _, err := s.CreateEnroll(ctx, enroll("cmd_unscoped_request", "unscoped-conversation"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(ctx, "cmd_unscoped_request", "failed", Patch{FailureCode: "fixture", FailureSummary: "fixture"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AdmitRemoval(ctx, "ctl_unscoped_request", b.ID, "operator", json.RawMessage(`{"conversation":"delete"}`), nil); err != nil {
		t.Fatal(err)
	}
	var kind, reason string
	var fence int
	var disposition, action string
	if err := s.db.QueryRow(`SELECT r.kind,r.fence,COALESCE(r.pending_reason,''),l.disposition,l.required_action FROM obligation_links l
 JOIN cleanup_resources r ON r.resource_id=l.resource_id WHERE l.control_id='ctl_unscoped_request' AND r.kind='native_disposition_request'`).
		Scan(&kind, &fence, &reason, &disposition, &action); err != nil {
		t.Fatal(err)
	}
	if fence != 0 || disposition != "not_performed" || action != "delete" || reason == "" {
		t.Fatalf("request item: fence=%d disposition=%s action=%s reason=%q", fence, disposition, action, reason)
	}
	var owned int
	if err := s.db.QueryRow(`SELECT count(*) FROM native_ownerships`).Scan(&owned); err != nil || owned != 0 {
		t.Fatalf("the request created %d ownership rows (err %v)", owned, err)
	}
}

func TestInspectionResourceKindIsReportedDistinctly(t *testing.T) {
	if reportResourceKinds[ResourceInspection] != "inspection" || reportResourceKinds[ResourceLaunchAttempt] != "launch_attempt" {
		t.Fatalf("resource kinds = %v", reportResourceKinds)
	}
}
