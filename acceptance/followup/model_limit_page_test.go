//go:build acceptance && workerhost

package followup

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// one real Web UI, real core and real
// session-manager journey with fake Claude. A limited worker changes model and
// retries at once; failed read-back and capability refusal keep the dialog open
// And leave the limited worker unchanged.
func TestPageModelChangeAtLimit(t *testing.T) {
	r := newNmRoom(t)
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	r.arControl(r.member, reset, reset, 0)
	r.arTrigger(t, r.member, "model-limit success trigger")
	framesBeforeSuccess := r.frameCount()
	r.arControl(r.member, time.Time{}, time.Time{}, 0)

	_, wait, signal := nmBrowser(t, r.f, map[string]any{
		"driver": "model-limit-journey.mjs", "name": "nm-worker", "member": r.member,
		"oldModel": "sonnet", "oldEffort": "medium", "model": "haiku", "effort": nil,
	})
	success := wait("success")
	successCommand, _ := success["command_id"].(string)
	if command := r.waitCommand(r.member, successCommand, 60*time.Second); command.State != "done" {
		t.Fatalf("MODEL_LIMIT_PRODUCT_FAILURE: limited change command = %+v, want done", command)
	}
	r.waitIdle(r.member, 30*time.Second)
	r.wantPair(t, "haiku", "", "A-5 successful limited change")
	frames := r.arWaitFrame(t, r.member, framesBeforeSuccess+1, 10*time.Second, "the immediate retry note")
	if got := frames[framesBeforeSuccess].Text; got != arNote {
		t.Errorf("MODEL_LIMIT_PRODUCT_FAILURE: immediate retry frame = %q, want %q", got, arNote)
	}
	if submitted, ok := success["submitted_at_ms"].(float64); ok {
		if d := frames[framesBeforeSuccess].At.Sub(time.UnixMilli(int64(submitted))); d > time.Second+500*time.Millisecond {
			t.Errorf("MODEL_LIMIT_PRODUCT_FAILURE: retry note landed %s after the page submitted change_model, want within 1 s", d)
		}
	}
	signal("success-verified")

	reset = time.Now().Add(time.Hour).Truncate(time.Second)
	r.arControl(r.member, reset, reset, 0)
	failedBefore, _ := r.arTrigger(t, r.member, "model-limit failed-change trigger")
	framesBeforeFailure := r.frameCount()
	if err := os.WriteFile(filepath.Join(r.records, "set-model-mode"), []byte("ignore"), 0o600); err != nil {
		t.Fatal(err)
	}
	signal("failure-ready")
	failed := wait("failure-result")
	failedCommand, _ := failed["command_id"].(string)
	if command := r.waitCommand(r.member, failedCommand, 60*time.Second); command.State != "failed" || command.result() != nmUnconfirmed {
		t.Fatalf("MODEL_LIMIT_PRODUCT_FAILURE: unconfirmed limited change = %+v, want failed with %q", command, nmUnconfirmed)
	}
	r.wantPair(t, "haiku", "", "A-5 after failed limited change")
	failedAfter := r.arWorker(r.member)
	if failedAfter.State != "limited" || failedAfter.ResumesAt == nil || failedBefore.ResumesAt == nil || *failedAfter.ResumesAt != *failedBefore.ResumesAt {
		t.Errorf("MODEL_LIMIT_PRODUCT_FAILURE: failed change moved limited worker/resume: before %+v after %+v", failedBefore, failedAfter)
	}
	if got := r.frameCount(); got != framesBeforeFailure {
		t.Errorf("MODEL_LIMIT_PRODUCT_FAILURE: failed change started a retry: frames %d -> %d", framesBeforeFailure, got)
	}
	if err := os.Remove(filepath.Join(r.records, "set-model-mode")); err != nil {
		t.Fatal(err)
	}
	signal("failure-verified")

	refusedBefore := r.arWorker(r.member)
	framesBeforeRefusal := r.frameCount()
	refused := wait("refused")
	refusedCommand, _ := refused["command_id"].(string)
	command := r.waitCommand(r.member, refusedCommand, 60*time.Second)
	const refusal = "Claude Code doesn't offer the model absent. Choose one of the models it lists."
	if command.State != "refused" || command.result() != refusal {
		t.Fatalf("MODEL_LIMIT_PRODUCT_FAILURE: invalid limited change = %+v, want refused with %q", command, refusal)
	}
	r.wantPair(t, "haiku", "", "A-5 after refused limited change")
	refusedAfter := r.arWorker(r.member)
	if refusedAfter.State != "limited" || refusedAfter.ResumesAt == nil || refusedBefore.ResumesAt == nil || *refusedAfter.ResumesAt != *refusedBefore.ResumesAt {
		t.Errorf("MODEL_LIMIT_PRODUCT_FAILURE: refused change moved limited worker/resume: before %+v after %+v", refusedBefore, refusedAfter)
	}
	if got := r.frameCount(); got != framesBeforeRefusal {
		t.Errorf("MODEL_LIMIT_PRODUCT_FAILURE: refused change started a retry: frames %d -> %d", framesBeforeRefusal, got)
	}
	signal("refused-verified")
	wait("done")

	status, state, text := r.arCommand(r.member, "stop", nil)
	if status != http.StatusCreated || state != "done" {
		t.Errorf("fixture cleanup: stop = %d/%s/%s", status, state, text)
	}
}
