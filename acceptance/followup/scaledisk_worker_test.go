//go:build acceptance && managedagents

package followup

// worker arm: a managed worker whose connector log has
// rotated (current plus .1 to .3) is removed with Remove; its log files go,
// every other member's log and unattached.log stay. fake-claude, no model.
// The rotated files are placed by the test (the worker's connector writes the
// current file; the rotations are state a long-lived worker would have).
//
// Run: go test -tags 'acceptance managedagents' -count=1 -timeout 15m -run '^TestScalediskWorkerRemove$' -v ./acceptance/followup

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScalediskWorkerRemove(t *testing.T) {
	r := newManagedCodexRoom(t)
	res := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "create", "idempotency_key": "scaled-disk-worker", "args": map[string]any{
		"host": r.hostID, "template": "claude-worker", "folder": r.f.project, "model": "sonnet", "effort": "medium", "display_name": "scaled-disk-worker", "description": "", "autocompact": "auto"}})
	if res.Status != http.StatusCreated {
		t.Fatalf("create worker = %d %s", res.Status, res.Body)
	}
	var c struct {
		MemberID string `json:"member_id"`
		Command  codexCmd `json:"command"`
	}
	res.decode(t, &c)
	r.waitCmd(c.MemberID, c.Command.CommandID, 60*time.Second)
	r.f.waitFor(60*time.Second, func() bool { s, _, _ := r.worker(c.MemberID); return s == "running" }, "the worker running")
	dir := filepath.Join(r.f.project, ".teamup", "logs", "connectors")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	mine := []string{c.MemberID + ".log", c.MemberID + ".log.1", c.MemberID + ".log.2", c.MemberID + ".log.3"}
	others := []string{"mem_other0000000000000000000.log", "mem_other0000000000000000000.log.1", "unattached.log", "unattached.log.1"}
	for _, name := range append(append([]string{}, mine...), others...) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("2026-11-04T00:00:00.000Z sd-a22 "+name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if cmd := r.run(c.MemberID, "remove", map[string]any{"conversation": "keep"}, 90*time.Second); cmd.State != "done" {
		t.Fatalf("remove: %+v", cmd)
	}
	r.f.waitFor(15*time.Second, func() bool {
		for _, name := range mine {
			if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
				return false
			}
		}
		return true
	}, "the removed worker's log files gone")
	for _, name := range others {
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s was touched by the removal: %v", name, err)
		}
	}
}
