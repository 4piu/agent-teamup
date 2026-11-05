//go:build acceptance && p6one

package followup

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// HOSTWORDS (AT-284/AT-255) A-6, H-4 arm: the real host with the fake app, in a
// scratch room. A Create into a missing folder ends with the folder sentence,
// the host named as GET /v1/hosts names it, once.

func hwHistory(t *testing.T, h *p6RealHost, member string) string {
	t.Helper()
	out, _, _ := h.f.run("worker", "history", member)
	return out
}

// hwHostName is the host's name as GET /v1/hosts gives it.
func hwHostName(t *testing.T, h *p6RealHost) string {
	t.Helper()
	var doc struct {
		Hosts []struct {
			HostID string `json:"host_id"`
			Name   string `json:"display_name"`
		} `json:"hosts"`
	}
	h.f.do("GET", "/v1/hosts", h.owner, nil).decode(t, &doc)
	for _, host := range doc.Hosts {
		if host.HostID == h.hostID {
			return host.Name
		}
	}
	t.Fatalf("host %s not listed: %+v", h.hostID, doc)
	return ""
}

func TestHostwordsA6CreateIntoMissingFolder(t *testing.T) {
	h := newP6RealHost(t)
	missing := filepath.Join(h.f.root, "no-such-folder")
	out, errOut, code := h.f.run("worker", "create", "--template", "claude-worker", "--folder", missing,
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
	want := "The folder " + missing + " doesn't exist on " + hwHostName(t, h) + "."
	var history string
	h.f.waitFor(30*time.Second, func() bool {
		history = hwHistory(t, h, member)
		return strings.Contains(history, "doesn't exist") || strings.Contains(history, "unexpected error")
	}, "the create's result in history")
	t.Logf("history:\n%s", history)
	if got := strings.Count(history, want); got != 1 {
		t.Errorf("H-4: history holds %q %d times, want once\n%s", want, got, history)
	}
}
