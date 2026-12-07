//go:build acceptance && managedagents && linux

package followup

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Stop and Start resume the same session under a new nonce.
func TestManagedOpenCodeStopStartResumes(t *testing.T) {
	r := newManagedOpenCodeRoom(t)
	m, ses := r.createOC("startup-worker")
	r.ocTurn(m, ses, "(BEFORE-RESTART) Do nothing and end your turn.", "BEFORE-RESTART", false, 240*time.Second)
	_, before := r.mcpChildOf(ses)
	if before == nil || before["TEAMUP_MANAGED_NONCE"] == "" {
		t.Fatalf("the managed connector runs with its launch environment: %v", before)
	}
	if c := r.run(m, "stop", nil, 60*time.Second); c.State != "done" {
		t.Fatalf("stop: %+v", c)
	}
	r.f.waitFor(30*time.Second, func() bool { s, _, _ := r.worker(m); return s == "stopped" }, "worker stopped")
	if c := r.run(m, "start", nil, 90*time.Second); c.State != "done" {
		t.Fatalf("start: %+v", c)
	}
	r.waitIdle(m, 90*time.Second)
	if got := r.session(m); got != ses {
		t.Errorf("Start resumes the same session: %s then %s", ses, got)
	}
	_, after := r.mcpChildOf(ses)
	if after == nil || after["TEAMUP_MANAGED_NONCE"] == before["TEAMUP_MANAGED_NONCE"] {
		t.Errorf("the MCP child is spawned with the new nonce: old %s new %v", before["TEAMUP_MANAGED_NONCE"], after)
	}
	conn, err := net.Dial("unix", filepath.Join(r.f.project, ".teamup", "runtime", "host-link.sock"))
	if err != nil {
		t.Fatalf("fixture precondition: the host's managed link: %v", err)
	}
	defer conn.Close()
	hello, _ := json.Marshal(map[string]any{"type": "hello", "protocol": 1, "member_id": m, "launch_nonce": before["TEAMUP_MANAGED_NONCE"]})
	_, _ = conn.Write(append(hello, '\n'))
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, _ := bufio.NewReader(conn).ReadString('\n')
	if !strings.Contains(line, `"refused"`) || !strings.Contains(line, "stale_launch") {
		t.Errorf("a stale-nonce hello is refused with stale_launch: %q", line)
	}
	s := r.mustWorkerServer(ses)
	code, body := s.do(http.MethodGet, "/api/session/"+ses+"/message", nil)
	if code != http.StatusOK || !strings.Contains(string(body), "BEFORE-RESTART") {
		t.Errorf("the history is kept: %d %.200s", code, body)
	}
}
