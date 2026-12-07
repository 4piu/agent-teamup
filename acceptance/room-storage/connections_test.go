//go:build acceptance

package p3storage

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	tookOverText = "Another connection took over this member."
	idleWindow   = 60 * time.Second
)

// presenceEvents counts operator-stream frames after cutoff that mention the
// member and a presence or connection change.
func presenceEvents(l *ledger, member string, cutoff time.Time) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, fr := range l.frames {
		if fr.At.Before(cutoff) || !strings.Contains(fr.Data, member) {
			continue
		}
		low := strings.ToLower(fr.Event + " " + fr.Data)
		if strings.Contains(low, "presence") || strings.Contains(low, "connection") {
			out = append(out, fr.Event+" "+fr.Data)
		}
	}
	return out
}

// Two connector processes act as one member. The first is replaced, says
// so in its stderr and next tool result, and stays down for 60 s: no presence
// or connection event for the member reaches an operator stream after the
// replacement, and the first connector's stderr shows no reconnect attempt
func TestReplacedClientStaysDown(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	const session = "5a1c0de0-1111-4222-8333-944455566677"
	first := f.startClaude(session)
	first.join("open-first-room-connection")
	if text, isErr := first.inbox(); isErr {
		t.Fatalf("fixture precondition: the first connector cannot read its inbox: %s", text)
	}
	watch := f.openLedger(op, f.through(op))
	second := f.startClaude(session)
	second.join("open-second-room-connection")
	if text, isErr := second.inbox(); isErr {
		t.Fatalf("fixture precondition: the second connector cannot read its inbox: %s", text)
	}
	f.waitFor(10*time.Second, func() bool { return strings.Contains(first.log(), tookOverText) }, "the first connector's stderr line "+tookOverText)
	text, _ := first.inbox()
	if !strings.Contains(text, tookOverText) {
		t.Fatalf("the replaced connector's next tool result lacks %q:\n%s", tookOverText, text)
	}
	logAtTakeover := first.log()
	var memberID string
	for _, m := range f.members(op) {
		if m.Kind == "agent" {
			memberID = m.ID
		}
	}
	settled := time.Now().Add(3 * time.Second) // the replacer's own events come first
	time.Sleep(3 * time.Second)
	start := time.Now()
	for time.Since(start) < idleWindow {
		time.Sleep(5 * time.Second)
		if again, _ := second.inbox(); strings.Contains(again, tookOverText) {
			t.Fatalf("after %s the first connector took the member back; the second was replaced:\n%s", time.Since(start), again)
		}
	}
	if events := presenceEvents(watch, memberID, settled); len(events) > 0 {
		t.Fatalf("%d presence/connection event(s) for the member in the 60 s after the replacement, want none:\n%s", len(events), strings.Join(events, "\n"))
	}
	tail := strings.TrimPrefix(first.log(), logAtTakeover)
	if low := strings.ToLower(tail); strings.Contains(low, "reconnect") || strings.Contains(low, "connecting") {
		t.Fatalf("the replaced connector's stderr shows a reconnect attempt:\n%s", tail)
	}
	if after, _ := first.inbox(); !strings.Contains(after, tookOverText) {
		t.Fatalf("after 60 s the first connector no longer reports being replaced:\n%s", after)
	}
	if strings.Count(second.log(), tookOverText) != 0 {
		t.Fatalf("the second connector logged a takeover:\n%s", second.log())
	}
}

// Removing a connected member closes its connection at once, and the same
// Identity is then refused with not_a_member (allow_dismissed_rejoin off).
func TestRemovedMemberRefused(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	memberID, conn := f.connectOrFatal("c5", "Reconnecting agent")
	stream := f.openLedger(conn.Handle, f.through(op))
	m := f.member(op, memberID)
	r := f.do(http.MethodPost, "/v1/members/"+memberID+":dismiss", op, map[string]any{
		"expected_revision": m.Revision, "confirm": true,
		"options": map[string]any{"delete_native_session": false}, "idempotency_key": "dismiss-receipt",
	})
	if r.Status >= 300 {
		t.Fatalf("fixture precondition: dismiss: %d %s", r.Status, r.Body)
	}
	f.waitFor(5*time.Second, func() bool { _, ended := stream.ended(); return ended }, "the removed member's stream closing within 5 s")
	again := f.connect("c5", "Reconnecting agent", nil)
	if again.Result.Status < 400 || again.Result.errorCode() != "not_a_member" {
		t.Fatalf("reconnect after removal: want a refusal with error code not_a_member, got %d %s", again.Result.Status, again.Result.Body)
	}
}

// roomPID is the running room's process ID from `status --json`.
func (f *fixture) roomPID() int {
	f.t.Helper()
	var status struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal([]byte(f.must("status", "--json")), &status); err != nil || status.PID <= 0 {
		f.t.Fatalf("status has no pid: %v", err)
	}
	return status.PID
}

func processAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// exeSHA is the SHA-256 of the binary a process is running, read through
// /proc so a replaced file on disk cannot stand in for it.
func exeSHA(t *testing.T, pid int) string {
	t.Helper()
	data, err := os.ReadFile(sprintf("/proc/%d/exe", pid))
	if err != nil {
		t.Fatalf("read /proc/%d/exe: %v", pid, err)
	}
	return sha256Bytes(data)
}

// The real upgrade path exercises a
// protocol-1 Claude connector stays running while the room is stopped
// normally, the candidate built with BuildProtocol=2 is installed with the
// supported `teamup install --from`, the room starts on it, and the still
// running connector reconnects by itself, is refused with teamup_updated and
// shows the update sentence in its next tool result and its stderr.
// STORAGE_FIXTURE_CANDIDATE_CHECKOUT is a clean git checkout of the candidate. The override
// reaches the build through GOFLAGS, which `install --from` inherits. Follow-up
// raise the room minimum; a newer BuildProtocol alone is accepted.
// Preconditions that fail are reported as PRECONDITION NOT MET, not as a
// Product verdict.
func TestUpgradedRoomRefusesRunningConnector(t *testing.T) {
	checkout := os.Getenv("STORAGE_FIXTURE_CANDIDATE_CHECKOUT")
	if !filepath.IsAbs(checkout) {
		t.Fatal("PRECONDITION NOT MET: STORAGE_FIXTURE_CANDIDATE_CHECKOUT must name a clean git checkout of the candidate")
	}
	const sentence = "Teamup was updated. Restart this app to reconnect."
	f := newFixture(t)
	f.up()
	room1 := f.roomPID()
	coreBefore := sha256File(t, f.selectedCore())
	host := f.startClaude("c7c7c7c7-1111-4222-8333-944455566677")
	host.join("post-upgrade")
	if text, isErr := host.inbox(); isErr {
		t.Fatalf("fixture precondition: the connector cannot read its inbox before the upgrade: %s", text)
	}
	connectorSHA := exeSHA(t, host.pid)
	t.Logf("provenance: room pid %d, core sha256 %s, connector pid %d, connector exe sha256 %s", room1, coreBefore, host.pid, connectorSHA)

	f.down() // the supported, normal stop
	if !processAlive(host.pid) {
		t.Fatal("PRECONDITION NOT MET: the supported stop ended the connector process")
	}

	entry := filepath.Join(f.root, "teamup-entry")
	if _, err := os.Lstat(entry); err != nil {
		f.goBuild("", entry, "./cmd/teamup")
	}
	install := exec.Command(entry, "install", "--from", checkout)
	install.Dir = f.project
	install.Env = append(append([]string{}, f.env...),
		"GOFLAGS=-ldflags=-X=github.com/4piu/agent-teamup/internal/connectorprotocol.minConnectorProtocol=2",
		"GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "CGO_ENABLED=0",
		"GOMODCACHE="+goEnvValue("GOMODCACHE"), "GOCACHE="+goEnvValue("GOCACHE"), "GOROOT="+goEnvValue("GOROOT"))
	out, err := install.CombinedOutput()
	if err != nil {
		t.Fatalf("PRECONDITION NOT MET: the supported install --from was refused or failed: %v\n%s", err, out)
	}
	coreAfter := sha256File(t, f.selectedCore())
	if coreAfter == coreBefore {
		t.Fatalf("PRECONDITION NOT MET: install --from left the same core (sha256 %s)", coreAfter)
	}
	f.up()
	room2 := f.roomPID()
	t.Logf("provenance: upgraded core sha256 %s, room pid %d; connector still pid %d (alive %v, exe sha256 unchanged %v)",
		coreAfter, room2, host.pid, processAlive(host.pid), exeSHA(t, host.pid) == connectorSHA)
	if room2 == room1 || !processAlive(host.pid) || exeSHA(t, host.pid) != connectorSHA {
		t.Fatal("PRECONDITION NOT MET: the room did not restart, or the running connector changed")
	}
	// The room must now expect protocol 2: a protocol-1 bootstrap is refused.
	probe := f.do(http.MethodPost, "/v1/sessions/agent", "", map[string]any{
		"adapter_id": "scripted-log-writer", "adapter_version": "1", "subject_namespace": "fixture", "subject_value": "post-upgrade-probe",
		"display_name": "Upgrade probe", "connector_protocol": 1,
	})
	if probe.errorCode() != "teamup_updated" {
		t.Fatalf("PRECONDITION NOT MET: the upgraded room does not expect protocol 2 (a protocol-1 bootstrap got %d %s)", probe.Status, probe.Body)
	}

	var results []string
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		text, _ := host.inbox()
		results = append(results, text)
		if strings.Contains(text, sentence) {
			break
		}
		time.Sleep(3 * time.Second)
	}
	if !strings.Contains(results[len(results)-1], sentence) {
		t.Fatalf("within 60 s the connector's tool results never carried %q (it was not restarted):\n%s\nstderr:\n%s", sentence, strings.Join(results, "\n---\n"), host.log())
	}
	if !strings.Contains(host.log(), sentence) {
		t.Fatalf("the connector's stderr lacks %q:\n%s", sentence, host.log())
	}
	if exeSHA(t, host.pid) != connectorSHA {
		t.Fatal("the connector process changed binary during the case")
	}
}

func goEnvValue(name string) string {
	out, _ := exec.Command("go", "env", name).Output()
	return strings.TrimSpace(string(out))
}
