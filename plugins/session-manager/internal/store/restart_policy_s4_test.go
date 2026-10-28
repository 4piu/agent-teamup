package store

import (
	"context"
	"testing"
)

func TestClearForServerStartClearsRunningManagedOnly(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	running := recoveryHealthyBinding(t, s, "cmd_running_policy")
	stopped := recoveryHealthyBinding(t, s, "cmd_stopped_policy_long")
	if _, err := s.db.ExecContext(ctx, "UPDATE bindings SET desired_running=0 WHERE id=?", stopped.ID); err != nil {
		t.Fatal(err)
	}
	count, err := s.ClearForServerStart(ctx, recoveryServiceContext)
	if err != nil || count != 1 {
		t.Fatalf("cleared=%d, %v", count, err)
	}
	for _, id := range []string{running.ID, stopped.ID} {
		b, err := s.Get(ctx, id)
		if err != nil || b.DesiredRunning || b.RecoveryAttemptConsumed {
			t.Fatalf("binding=%+v, %v", b, err)
		}
	}
	if count, err = s.ClearForServerStart(ctx, recoveryServiceContext); err != nil || count != 0 {
		t.Fatalf("second clear=%d %v", count, err)
	}
}
