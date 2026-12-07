//go:build acceptance && workerhost

package followup

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// the real room and host, `claude` replaced by
// fake-claude (no model), in a scratch room.

const dwKeptText = "Claude Code can't delete a conversation from Teamup; it was kept."

func (h *managedRealHost) dwStore(t *testing.T) *sql.DB {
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

func (h *managedRealHost) dwCreate(t *testing.T, name string) (string, int) {
	t.Helper()
	out, errOut, code := h.f.run("agent", "create", "--template", "claude-worker", "--folder", h.f.project,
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

// Nov 4's shape. `remove {conversation: delete}` on a Claude Code
// Worker is carried out as keep: done, with the kept text, nothing left behind.
func TestDismissworkerRemoveDeleteOnClaudeCode(t *testing.T) {
	h := newManagedRealHost(t)
	db := h.dwStore(t)
	member, pid := h.dwCreate(t, "dw-a4")
	if dwRows(t, db, member) != 1 || !dwAlive(pid) {
		t.Fatalf("fixture precondition: worker has a host row and a live app (pid %d)", pid)
	}
	out, errOut, code := h.f.run("agent", "remove", member, "--yes", "--conversation", "delete", "--json")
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
		t.Errorf("remove {delete} on Claude Code must answer done, got %q (%q)", cmd.State, text)
	}
	if text != dwKeptText {
		t.Errorf("result text = %q, want %q", text, dwKeptText)
	}
	listed := false
	for _, m := range cf2List(t, h.f) {
		if m.ID == member && m.Membership != "dismissed" {
			listed = true
		}
	}
	if listed {
		t.Errorf("agent list still shows the removed member")
	}
	h.f.waitFor(30*time.Second, func() bool { return dwRows(t, db, member) == 0 }, "host store row deleted")
	if n := dwRows(t, db, member); n != 0 {
		t.Errorf("host store still has %d row(s) for the removed member", n)
	}
	for _, m := range h.f.members(h.owner) {
		if m.ID == member && m.Membership != "dismissed" {
			t.Errorf("member membership = %q, want dismissed", m.Membership)
		}
	}
	if dwAlive(pid) {
		t.Errorf("the app (pid %d) is still running", pid)
	}
}

// dwBaseCommit is main when dismiss-worker was frozen: the host that made Nov 4's orphan.
const dwBaseCommit = "0fbbf3bc"

// dwBaseBundle builds the session-manager host of dwBaseCommit from git and
// returns a plugin bundle folder around it (the candidate's bundle layout).
func (h *managedRealHost) dwBaseBundle(t *testing.T) string {
	t.Helper()
	f := h.f
	src := filepath.Join(f.root, "base-src")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	archive := exec.Command("sh", "-c", "git archive "+dwBaseCommit+" | tar -x -C "+src)
	archive.Dir = f.repoRoot()
	if out, err := archive.CombinedOutput(); err != nil {
		t.Fatalf("fixture precondition: export the base source %s: %v\n%s", dwBaseCommit, err, out)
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
	if out, err := exec.Command("cp", filepath.Join(src, "plugins", "session-manager", "manifest.json"), filepath.Join(bundle, "manifest.json")).CombinedOutput(); err != nil {
		t.Fatalf("fixture precondition: base manifest: %v\n%s", err, out)
	}
	return bundle
}

func (h *managedRealHost) dwSelectHost(t *testing.T, bundle string) {
	t.Helper()
	h.f.must("plugin", "disable", sessionManagerID, "--yes", "--json")
	if err := execIn(h.f, filepath.Join(h.f.root, "teamup-entry"), "install", bundle); err != nil {
		t.Fatalf("fixture precondition: select the host bundle %s: %v", bundle, err)
	}
	h.f.must("plugin", "enable", sessionManagerID, "--json")
}

// an orphan carried across an install. The base host makes
// Nov 4's orphan (remove {delete} refused, member dismissed, row stays); the
// Candidate host, started afterwards, must remove it and say so once.
func TestDismissworkerOrphanCarriedAcrossInstall(t *testing.T) {
	h := newManagedRealHost(t)
	candidate := filepath.Join(h.f.root, "manager-bundle")
	base := h.dwBaseBundle(t)
	h.dwSelectHost(t, base)
	h.f.waitFor(45*time.Second, func() bool {
		return len(sqliteFiles(filepath.Join(h.f.teamup(), "data", "host"))) > 0
	}, "the base host's store")
	db := h.dwStore(t)
	member, _ := h.dwCreate(t, "dw-a5")
	other, _ := h.dwCreate(t, "dismissal-other")
	out, errOut, code := h.f.run("agent", "remove", member, "--yes", "--conversation", "delete", "--json")
	if code != 0 {
		t.Fatalf("fixture precondition: remove admitted: exit %d\n%s%s", code, out, errOut)
	}
	var receipt struct {
		CommandID string `json:"command_id"`
	}
	(apiResult{Status: 200, Body: []byte(out)}).decode(t, &receipt)
	if cmd := h.waitCommand(member, receipt.CommandID, 60*time.Second); cmd.State != "refused" {
		t.Fatalf("fixture precondition: the base host refuses remove {delete} on Claude Code (Nov 4's shape): got %q", cmd.State)
	}
	for _, m := range h.f.members(h.owner) {
		if m.ID == member && m.Membership != "dismissed" {
			t.Fatalf("fixture precondition: the member is dismissed, got %q", m.Membership)
		}
	}
	if dwRows(t, db, member) != 1 {
		t.Fatal("fixture precondition: the orphan's host row stays")
	}

	h.dwSelectHost(t, candidate)
	line := "Worker " + member + " removed: the room no longer has this member."
	hostLog := func() string {
		data, _ := os.ReadFile(filepath.Join(h.f.teamup(), "logs", "plugins", sessionManagerID+".stderr.log"))
		return string(data)
	}
	// Within one heartbeat (30 s) of the connect; 45 s allows the start and connect.
	deadline := time.Now().Add(45 * time.Second)
	for dwRows(t, db, member) != 0 && time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
	}
	if n := dwRows(t, db, member); n != 0 {
		t.Errorf("the candidate host left %d row(s) for the dismissed member", n)
	}
	if got := strings.Count(hostLog(), line); got != 1 {
		t.Errorf("host log holds %q %d times, want once", line, got)
	}
	if dwRows(t, db, other) != 1 {
		t.Errorf("the other worker's row was touched")
	}
}
