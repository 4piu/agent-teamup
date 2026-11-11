//go:build acceptance && p6one

package followup

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// AT-310 HOSTGAP I-1 (real room, real host service, fake claude, no model):
// the host's stream registration is held by the test seam
// (TEAMUP_ENABLE_TEST_COMMANDS=1 + TEAMUP_TEST_HOLD_HOST_STREAM=<file>); a
// create admitted while it is held must be dispatched within 5 s of the
// stream opening (H-1) and the worker reaches running. On a host without H-1
// the command stays pending: nothing wakes the host for it.
func TestHGI1CommandAdmittedBeforeTheStreamOpensIsActedOn(t *testing.T) {
	hold := filepath.Join(t.TempDir(), "hold-host-stream")
	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEAMUP_TEST_HOLD_HOST_STREAM", hold)
	h := newP6RealHost(t) // up, plugin enabled, host listed with its report: the host is held before its stream
	c := h.create("hg-worker", "sonnet", "medium")
	// Held: the command is admitted and pending, nothing has dispatched it.
	time.Sleep(2 * time.Second)
	if cmd := h.waitCommandState(c.MemberID, c.Command.CommandID); cmd != "pending" {
		t.Fatalf("fixture precondition: while the stream is held the create is pending, got %q", cmd)
	}
	released := time.Now()
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 5*time.Second)
	if cmd.State != "done" {
		t.Fatalf("H-1: the create ends done within 5 s of the stream opening: %+v after %s", cmd, time.Since(released))
	}
	h.waitState(c.MemberID, "running", 30*time.Second)
}

func (h *p6RealHost) waitCommandState(member, id string) string {
	h.f.t.Helper()
	var cmd p6Command
	h.f.do("GET", "/v1/workers/"+member+"/commands/"+id, h.owner, nil).decode(h.f.t, &cmd)
	return cmd.State
}
