//go:build acceptance && workerhost

package followup

import (
	"testing"
	"time"
)

func TestNextmodelPageClaude(t *testing.T) {
	for _, viewport := range []string{"desktop", "phone"} {
		t.Run(viewport, func(t *testing.T) {
			r := newNmRoom(t)
			r.hold("(HOLD)")
			beforeTurns, beforeFrames := len(r.turnsOf("start")), r.frameCount()
			_, wait, signal := nmBrowser(t, r.f, map[string]any{"name": "nm-worker", "member": r.member, "oldModel": "sonnet", "oldEffort": "medium", "model": "haiku", "effort": nil, "viewport": viewport})
			c := wait("submitted")["command_id"].(string)
			if r.command(c).State != "pending" || !r.busy(r.member) {
				t.Fatal("held change not pending/busy")
			}
			r.wantPair(t, "sonnet", "medium", "held page change")
			if len(r.switches()) != 0 || len(r.turnsOf("start")) != beforeTurns || r.frameCount() != beforeFrames {
				t.Fatal("change wrote to or woke held app")
			}
			checkFirstIdle := nmAuditIdle(t, r.f, r.member, "haiku", nil)
			r.release("release-" + r.member)
			signal("released")
			wait("applied")
			checkFirstIdle()
			nmPageCompletion(t, r.f, r.owner, r.member, c)
			ends := r.turnsOf("end")
			if len(ends) == 0 || ends[len(ends)-1].Model != "sonnet" {
				t.Fatalf("held turn changed model: %+v", ends)
			}
			if len(r.turnsOf("start")) != beforeTurns || r.frameCount() != beforeFrames {
				t.Fatal("change started a turn or landing")
			}
			if next := r.nextTurnModel(t); next != "haiku" {
				t.Fatalf("next model %q", next)
			}
			signal("verified")
			wait("done")
			r.waitIdle(r.member, 30*time.Second)
		})
	}
}
