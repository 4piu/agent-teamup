//go:build acceptance && workerhost

package followup

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// HOSTGAP (real room, real host service, fake claude, no model):
// the host's stream registration is held by the test seam
// (TEAMUP_ENABLE_TEST_COMMANDS=1 + TEAMUP_TEST_HOLD_HOST_STREAM=<file>); a
// create admitted while it is held must be dispatched within 5 s of the
// stream opening and the worker reaches running. On the older host,
// The command stays pending: nothing wakes the host for it.
func TestCommandAdmittedBeforeTheStreamOpensIsActedOn(t *testing.T) {
	hold := filepath.Join(t.TempDir(), "hold-host-stream")
	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEAMUP_TEST_HOLD_HOST_STREAM", hold)
	h := newManagedRealHost(t) // up, plugin enabled, host listed with its report: the host is held before its stream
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
		t.Fatalf("the create ends done within 5 s of the stream opening: %+v after %s", cmd, time.Since(released))
	}
	h.waitState(c.MemberID, "running", 30*time.Second)
}

func (h *managedRealHost) waitCommandState(member, id string) string {
	h.f.t.Helper()
	var cmd managedCommand
	h.f.do("GET", "/v1/workers/"+member+"/commands/"+id, h.owner, nil).decode(h.f.t, &cmd)
	return cmd.State
}

// hgBaseCommit provides a host that misses commands admitted before stream registration.
const hgBaseCommit = "5f6bd719"

// hgBaseBundle builds the session-manager host of hgBaseCommit from git and
// returns a plugin bundle folder around it (the candidate's bundle layout).
func (h *managedRealHost) hgBaseBundle(t *testing.T) string {
	t.Helper()
	f := h.f
	src := filepath.Join(f.root, "base-src")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	archive := exec.Command("sh", "-c", "git archive "+hgBaseCommit+" | tar -x -C "+src)
	archive.Dir = f.repoRoot()
	if out, err := archive.CombinedOutput(); err != nil {
		t.Fatalf("fixture precondition: export the base source %s: %v\n%s", hgBaseCommit, err, out)
	}
	bundle := filepath.Join(f.root, "base-bundle")
	if out, err := exec.Command("cp", "-r", filepath.Join(f.root, "manager-bundle"), bundle).CombinedOutput(); err != nil {
		t.Fatalf("fixture precondition: copy the bundle layout: %v\n%s", err, out)
	}
	build := exec.Command("go", "build", "-o", filepath.Join(bundle, "teamup-session-manager"), "./cmd/teamup-session-manager")
	build.Dir = filepath.Join(src, "plugins", "session-manager")
	build.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("fixture precondition: build the base host: %v\n%s", err, out)
	}
	return bundle
}

// (owner's path): a room with an existing managed worker, the host
// upgraded to the candidate, the room's host started, and a second worker
// created as soon as the install returns. Both workers reach running; the
// Existing one keeps its conversation.
func TestSecondWorkerRightAfterTheHostStarts(t *testing.T) {
	h := newManagedRealHost(t)
	candidate := filepath.Join(h.f.root, "manager-bundle")
	h.dwSelectHost(t, h.hgBaseBundle(t))
	h.f.waitFor(45*time.Second, func() bool { return len(sqliteFiles(filepath.Join(h.f.teamup(), "data", "host"))) > 0 }, "the base host's store")
	first, _ := h.dwCreate(t, "hg-first")
	before := h.launches()

	h.dwSelectHost(t, candidate) // the install; the new host is starting
	second := h.create("hg-second", "sonnet", "medium")
	if cmd := h.waitCommand(second.MemberID, second.Command.CommandID, 60*time.Second); cmd.State != "done" {
		t.Fatalf("the second create ends done: %+v", cmd)
	}
	h.waitState(second.MemberID, "running", 30*time.Second)
	h.waitState(first, "running", 30*time.Second)
	for _, l := range h.launches() {
		if l.Env["TEAMUP_MANAGED_MEMBER"] == first && l.Env["TEAMUP_MANAGED_SUBJECT"] != before[0].Env["TEAMUP_MANAGED_SUBJECT"] {
			t.Errorf("the existing worker keeps its conversation: %q then %q", before[0].Env["TEAMUP_MANAGED_SUBJECT"], l.Env["TEAMUP_MANAGED_SUBJECT"])
		}
	}
}
