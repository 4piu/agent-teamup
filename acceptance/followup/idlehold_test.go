//go:build acceptance && workerhost

package followup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A
// switched-on managed worker holds an on-demand room up; a BYOC connector's
// background traffic does not. Scratch room with TEAMUP_TEST_IDLE_TIMEOUT 10 s and
// no manual hold, the real session-manager host with the model-free fake app.
// Each case builds its own room, so the cases run in parallel shards.
//
// Run: go test -tags 'acceptance workerhost' -count=1 -parallel 6 -timeout 20m -v -run '^TestIdlehold' ./acceptance/followup

const (
	ihIdle       = 10 * time.Second // TEAMUP_TEST_IDLE_TIMEOUT
	ihRecheck    = 15 * time.Second // the idle gate's recheck delay
	ihStopWithin = ihIdle + ihRecheck + 500*time.Millisecond
)

// ihRoom is an on-demand room (no manual hold) with the real host and the fake app.
type ihRoom struct {
	*managedRealHost
}

func newIhRoom(t *testing.T) *ihRoom {
	t.Helper()
	f := newFixture(t)
	f.env = append(f.env, fmt.Sprintf("TEAMUP_TEST_IDLE_TIMEOUT=%ds", int(ihIdle/time.Second)))
	f.installSessionManager()
	dir := filepath.Join(f.root, "fakeclaude")
	f.goBuildTagged(".", filepath.Join(dir, "claude"), "./acceptance/followup/fake-claude", "acceptance")
	section, _ := json.Marshal(map[string]any{"claude_binary": filepath.Join(dir, "claude")})
	f.writeCfg("plugins/"+sessionManagerID+".json", string(section))
	tpl, _ := json.Marshal(map[string]any{"claude-worker": map[string]any{"adapter": "claude-stream-json", "model": "sonnet", "reasoning_effort": "medium"}})
	f.writeCfg("templates.json", string(tpl))
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "5000", "fetch_interval_ms", "2000"))
	f.must("server", "ensure")
	f.must("plugin", "enable", sessionManagerID, "--json")
	h := &managedRealHost{f: f, owner: f.operator(), records: filepath.Join(dir, "records")}
	var hosts struct {
		Hosts []struct {
			HostID string          `json:"host_id"`
			Report json.RawMessage `json:"report"`
		} `json:"hosts"`
	}
	f.waitFor(30*time.Second, func() bool {
		res := f.do(http.MethodGet, "/v1/hosts", h.owner, nil)
		return res.Status == http.StatusOK && json.Unmarshal(res.Body, &hosts) == nil && len(hosts.Hosts) == 1 && string(hosts.Hosts[0].Report) != "null"
	}, "the session-manager host listed with its capability report")
	h.hostID = hosts.Hosts[0].HostID
	return &ihRoom{h}
}

// worker creates a managed worker and waits until it is running and idle.
func (r *ihRoom) worker(name string) managedCreated {
	r.f.t.Helper()
	c := r.create(name, "sonnet", "medium")
	if cmd := r.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second); cmd.State != "done" {
		r.f.t.Fatalf("fixture precondition: the create ends done: %+v", cmd)
	}
	r.waitState(c.MemberID, "running", 30*time.Second)
	r.f.waitFor(30*time.Second, func() bool { return r.llWorker(c.MemberID).idle() }, "the worker running and idle")
	return c
}

// ihStatus is `status --json` (a passive probe).
type ihStatus struct {
	State string `json:"state"`
	PID   int    `json:"pid"`
	Phase string `json:"phase"`
}

func (r *ihRoom) status() ihStatus {
	out, _, _ := r.f.run("status", "--json")
	var s ihStatus
	_ = json.Unmarshal([]byte(out), &s)
	return s
}

// stateQuietly reads a worker through a request marked Teamup-Intent: passive,
// which never counts as activity, and returns its state and sub-state.
func (r *ihRoom) stateQuietly(member string) (state, sub string, ok bool) {
	socket := r.f.socket()
	if socket == "" {
		return "", "", false
	}
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
	req, _ := http.NewRequest(http.MethodGet, "http://teamup.local/v1/members/"+member, nil)
	req.Header.Set("Authorization", "TeamupSession "+r.owner)
	req.Header.Set("Teamup-Intent", "passive")
	resp, err := client.Do(req)
	if err != nil {
		return "", "", false
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var doc struct {
		Worker *llWorker `json:"worker"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.Worker == nil {
		return "", "", false
	}
	if doc.Worker.SubState != nil {
		sub = *doc.Worker.SubState
	}
	return doc.Worker.State, sub, true
}

// aliveFor fails unless the same server process stays up and running for d,
// checking every 2 s with passive probes only.
func (r *ihRoom) aliveFor(d time.Duration, what string) {
	r.f.t.Helper()
	pid := r.status().PID
	if pid == 0 {
		r.f.t.Fatalf("fixture precondition: the room runs (%s)", what)
	}
	start := time.Now()
	for time.Since(start) < d {
		s := r.status()
		if s.State != "running" || s.PID != pid {
			r.f.t.Fatalf("%s: the room is %q (pid %d, was %d) after %s; it must stay up for %s (idle_timeout %s)", what, s.State, s.PID, pid, time.Since(start).Round(time.Second), d, ihIdle)
		}
		time.Sleep(2 * time.Second)
	}
}

// stopsWithin waits for the room to stop and returns how long it took from from.
func (r *ihRoom) stopsWithin(from time.Time, bound time.Duration, what string) time.Duration {
	r.f.t.Helper()
	for r.status().State == "running" {
		if time.Since(from) > bound {
			r.f.t.Fatalf("%s: the room is still up %s after the last request or hold (bound idle_timeout 10 s + recheck 15 s)", what, time.Since(from).Round(time.Second))
		}
		time.Sleep(500 * time.Millisecond)
	}
	return time.Since(from)
}

// One switched-on worker, no requests for 60 s: the room stays up.
func TestIdleholdWorkerHoldsRoom(t *testing.T) {
	t.Parallel()
	r := newIhRoom(t)
	c := r.worker("ih-a1")
	r.aliveFor(60*time.Second, "while the enabled worker is quiet")
	if st, sub, ok := r.stateQuietly(c.MemberID); !ok || st != "running" || sub != "idle" {
		t.Errorf("the worker reads %q/%q after 60 s of quiet, want running/idle", st, sub)
	}
}

// After one switched-on worker has kept the room up for 60 s without
// requests, stop it. The room stops within the idle timeout plus one recheck.
func TestIdleholdLastHoldReleased(t *testing.T) {
	t.Parallel()
	r := newIhRoom(t)
	c := r.worker("ih-a2")
	r.aliveFor(60*time.Second, "before stopping the worker")
	r.f.must("agent", "stop", c.MemberID)
	stopped := time.Now()
	r.f.waitFor(20*time.Second, func() bool { st, _, ok := r.stateQuietly(c.MemberID); return !ok || st == "stopped" }, "the worker reads stopped")
	took := r.stopsWithin(stopped, ihStopWithin, "after stopping the worker")
	t.Logf("the room stopped %s after the stop command", took.Round(100*time.Millisecond))
}

// The room stays up during a 60 s fake turn with no Teamup calls,
// and the turn ends normally.
func TestIdleholdLongTurnKeepsRoom(t *testing.T) {
	t.Parallel()
	r := newIhRoom(t)
	c := r.worker("ih-a3")
	r.f.post(r.f.sender(), r.f.channelID(r.owner), c.MemberID, "ih-a3 (BUSY60) a long turn", nil)
	r.f.waitFor(40*time.Second, func() bool { return len(r.landedFrames()) >= 1 }, "the app takes the message")
	r.aliveFor(55*time.Second, "during the long turn")
	r.f.waitFor(40*time.Second, func() bool {
		done, _ := filepath.Glob(filepath.Join(r.records, "turn-done-*.json"))
		return len(done) == 1
	}, "the 60 s turn finishes")
	r.f.waitFor(30*time.Second, func() bool { st, sub, ok := r.stateQuietly(c.MemberID); return ok && st == "running" && sub == "idle" }, "the worker is running and idle after the turn")
}

// A worker in needs_you doesn't hold the room.
func TestIdleholdNeedsYouDoesNotHold(t *testing.T) {
	t.Parallel()
	r := newIhRoom(t)
	c := r.worker("ih-a4")
	last := time.Now()
	r.f.post(r.f.sender(), r.f.channelID(r.owner), c.MemberID, "ih-a4 (AUTHFAIL) the app asks to sign in", nil)
	r.f.waitFor(40*time.Second, func() bool { st, _, ok := r.stateQuietly(c.MemberID); return ok && st == "needs_you" }, "the worker reads needs_you")
	took := r.stopsWithin(last, ihStopWithin+10*time.Second, "after the worker needs attention")
	t.Logf("the room stopped %s after the last request (the message)", took.Round(100*time.Millisecond))
}

// hostPID is the exact PID of this room's session-manager host.
func (r *ihRoom) hostPID() int {
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range dirs {
		cmdline, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err != nil || !strings.Contains(string(cmdline), "teamup-session-manager") || !strings.Contains(string(cmdline), r.f.project) {
			continue
		}
		var pid int
		if _, err := fmt.Sscanf(filepath.Base(dir), "%d", &pid); err == nil {
			return pid
		}
	}
	return 0
}

// The worker's last report says running, but its host's service
// session has ended: the report holds nothing and the room stops.
func TestIdleholdDeadHostHoldsNothing(t *testing.T) {
	t.Parallel()
	r := newIhRoom(t)
	r.worker("ih-a5")
	r.aliveFor(30*time.Second, "before the host dies, while the running worker holds the room")
	// The room relaunches a service that was killed, at most three times within a
	// minute (internal/plugins/host.go maxUnexpectedRestarts); the host is killed by
	// its exact PID until no replacement comes, which is the state to test: a
	// worker report from a host with no live service session.
	var killed time.Time
	for kills := 1; ; kills++ {
		pid := r.hostPID()
		if pid == 0 {
			break
		}
		if kills > 6 {
			t.Fatalf("fixture precondition: the room keeps relaunching the host after %d kills", kills-1)
		}
		killed = time.Now()
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Fatalf("kill host %d: %v", pid, err)
		}
		time.Sleep(3 * time.Second)
	}
	if killed.IsZero() {
		t.Fatalf("fixture precondition: the host runs before it is killed")
	}
	took := r.stopsWithin(killed, ihStopWithin, "after the host session ends")
	t.Logf("the room stopped %s after the host session ended", took.Round(100*time.Millisecond))
}

// A connected, idle BYOC connector doesn't hold the room.
func TestIdleholdByocDoesNotHold(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.env = append(f.env, fmt.Sprintf("TEAMUP_TEST_IDLE_TIMEOUT=%ds", int(ihIdle/time.Second)))
	f.must("server", "ensure")
	f.must("connector", "claude", "install")
	host := f.startClaude("1d1e401d-0006-4000-8000-000000000006")
	host.join("reminder-join")
	last := time.Now()
	r := &ihRoom{&managedRealHost{f: f}}
	// Only the connector's heartbeats and status reports reach the room now.
	took := r.stopsWithin(last, ihStopWithin, "after the BYOC connector’s last active request")
	t.Logf("the room stopped %s after the BYOC connector's last active request", took.Round(100*time.Millisecond))
}
