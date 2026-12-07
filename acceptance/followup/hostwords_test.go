//go:build acceptance && workerhost

package followup

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// arm: the real host with the fake app, in a
// scratch room. A Create into a missing folder ends with the folder sentence,
// once.

func hwHistory(t *testing.T, h *managedRealHost, member string) string {
	t.Helper()
	out, _, _ := h.f.run("agent", "history", member)
	return out
}

func TestHostwordsCreateIntoMissingFolder(t *testing.T) {
	h := newManagedRealHost(t)
	missing := filepath.Join(h.f.root, "no-such-folder")
	out, errOut, code := h.f.run("agent", "create", "--template", "claude-worker", "--folder", missing,
		"--model", "sonnet", "--effort", "medium", "--name", "hw-missing")
	if code != 0 || !strings.Contains(out+errOut, "Creating hw-missing") {
		t.Fatalf("fixture precondition: the create is admitted: exit %d\n%s%s", code, out, errOut)
	}
	member := ""
	for _, m := range h.f.members(h.owner) {
		if m.Name == "hw-missing" {
			member = m.ID
		}
	}
	if member == "" {
		t.Fatal("fixture precondition: the admitted create made no member named hw-missing")
	}
	want := "The folder " + missing + " doesn't exist on the machine that runs this agent."
	var history string
	h.f.waitFor(30*time.Second, func() bool {
		history = hwHistory(t, h, member)
		return strings.Contains(history, "doesn't exist") || strings.Contains(history, "unexpected error")
	}, "the create's result in history")
	t.Logf("history:\n%s", history)
	if got := strings.Count(history, want); got != 1 {
		t.Errorf("history holds %q %d times, want once\n%s", want, got, history)
	}
}
