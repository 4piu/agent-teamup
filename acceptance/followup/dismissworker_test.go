//go:build acceptance && p6one

package followup

import (
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// AT-294 DISMISSWORKER A-4 and A-5: the real room and host, `claude` replaced by
// fake-claude (no model), in a scratch room. Rules D-1, D-2, D-3.

const dwKeptText = "Claude Code can't delete a conversation from Teamup; it was kept."

func (h *p6RealHost) dwStore(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(h.f.teamup(), "data", "host", h.hostID+".sqlite3")
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func dwRows(t *testing.T, db *sql.DB, member string) int {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM workers WHERE member_id=?", member).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func dwAlive(pid int) bool { return pid > 0 && syscall.Kill(pid, 0) == nil }

func (h *p6RealHost) dwCreate(t *testing.T, name string) (string, int) {
	t.Helper()
	out, errOut, code := h.f.run("worker", "create", "--template", "claude-worker", "--folder", h.f.project,
		"--model", "sonnet", "--effort", "medium", "--name", name, "--json")
	if code != 0 {
		t.Fatalf("fixture precondition: create %s exited %d\n%s%s", name, code, out, errOut)
	}
	member, _ := cf2Created(t, out)
	h.waitState(member, "running", 60*time.Second)
	for _, l := range h.launches() {
		if l.Env["TEAMUP_MANAGED_MEMBER"] == member {
			return member, l.PID
		}
	}
	t.Fatalf("fixture precondition: no launch record for %s", member)
	return "", 0
}

// A-4 (D-2): Nov 4's shape. `remove {conversation: delete}` on a Claude Code
// worker is carried out as keep: done, with the kept text, nothing left behind.
func TestDismissworkerA4RemoveDeleteOnClaudeCode(t *testing.T) {
	h := newP6RealHost(t)
	db := h.dwStore(t)
	member, pid := h.dwCreate(t, "dw-a4")
	if dwRows(t, db, member) != 1 || !dwAlive(pid) {
		t.Fatalf("fixture precondition: worker has a host row and a live app (pid %d)", pid)
	}
	out, errOut, code := h.f.run("worker", "remove", member, "--yes", "--conversation", "delete", "--json")
	if code != 0 {
		t.Fatalf("fixture precondition: remove admitted: exit %d\n%s%s", code, out, errOut)
	}
	var receipt struct {
		CommandID string `json:"command_id"`
	}
	(apiResult{Status: 200, Body: []byte(out)}).decode(t, &receipt)
	cmd := h.waitCommand(member, receipt.CommandID, 60*time.Second)
	text := ""
	if cmd.ResultText != nil {
		text = *cmd.ResultText
	}
	t.Logf("remove delete: state=%s result_text=%q", cmd.State, text)
	if cmd.State != "done" {
		t.Errorf("D-2: remove {delete} on Claude Code must answer done, got %q (%q)", cmd.State, text)
	}
	if text != dwKeptText {
		t.Errorf("D-2: result text = %q, want %q", text, dwKeptText)
	}
	listed := false
	for _, m := range cf2List(t, h.f) {
		if m.ID == member && m.Membership != "dismissed" {
			listed = true
		}
	}
	if listed {
		t.Errorf("D-2: worker list still shows the removed member")
	}
	h.f.waitFor(30*time.Second, func() bool { return dwRows(t, db, member) == 0 }, "host store row deleted")
	if n := dwRows(t, db, member); n != 0 {
		t.Errorf("D-2: host store still has %d row(s) for the removed member", n)
	}
	for _, m := range h.f.members(h.owner) {
		if m.ID == member && m.Membership != "dismissed" {
			t.Errorf("D-2: member membership = %q, want dismissed", m.Membership)
		}
	}
	if dwAlive(pid) {
		t.Errorf("D-2: the app (pid %d) is still running", pid)
	}
}

// A-5 (D-3, D-1): the host is down while a managed member is dismissed. When it
// starts again, its row is removed, the app is gone, and the D-1 line is written.
func TestDismissworkerA5MemberDismissedWhileHostDown(t *testing.T) {
	h := newP6RealHost(t)
	db := h.dwStore(t)
	member, pid := h.dwCreate(t, "dw-a5")
	other, otherPID := h.dwCreate(t, "dw-a5-other")
	if dwRows(t, db, member) != 1 {
		t.Fatal("fixture precondition: worker has a host row")
	}
	h.f.must("plugin", "disable", sessionManagerID, "--yes", "--json")
	var doc struct {
		Revision int `json:"revision"`
	}
	h.f.do(http.MethodGet, "/v1/members/"+member, h.owner, nil).decode(t, &doc)
	if d := h.f.do(http.MethodPost, "/v1/members/"+member+":dismiss", h.owner, map[string]any{"expected_revision": doc.Revision, "confirm": true, "idempotency_key": "dw-a5-dismiss", "options": map[string]any{"delete_native_session": false}}); d.Status != http.StatusOK {
		t.Fatalf("fixture precondition: dismiss while the host is down = %d %s", d.Status, d.Body)
	}
	if dwRows(t, db, member) != 1 {
		t.Fatal("fixture precondition: the host was down, so its row is still there")
	}
	t.Logf("before restart: app pid %d alive=%v", pid, dwAlive(pid))
	h.f.must("plugin", "enable", sessionManagerID, "--json")
	line := "Worker " + member + " removed: the room no longer has this member."
	hostLog := func() string {
		data, _ := os.ReadFile(filepath.Join(h.f.teamup(), "logs", "plugins", sessionManagerID+".stderr.log"))
		return string(data)
	}
	// Within one heartbeat of the connect (the heartbeat is 30 s; 45 s allows the connect).
	h.f.waitFor(45*time.Second, func() bool { return dwRows(t, db, member) == 0 }, "host row removed after the host starts")
	if n := dwRows(t, db, member); n != 0 {
		t.Errorf("D-3/D-1: host store still has %d row(s) for the dismissed member", n)
	}
	if dwAlive(pid) {
		t.Errorf("D-3/D-1: the dismissed member's app (pid %d) is still running", pid)
	}
	if got := strings.Count(hostLog(), line); got != 1 {
		t.Errorf("D-1: host log holds %q %d times, want once", line, got)
	}
	if dwRows(t, db, other) != 1 {
		t.Errorf("D-3: the other worker's row was touched")
	}
	_ = otherPID
}
