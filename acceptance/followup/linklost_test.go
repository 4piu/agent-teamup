//go:build acceptance && p6one

package followup

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// LINKLOST (AT-275, implementation/2026-11-04-linklost-managed-link-loss-
// restarts-app-contract-claude.md §Acceptance A-1 to A-5): a managed worker whose
// connector is gone while its app keeps running is restarted. The real
// session-manager host and the real Claude managed connector, with `claude`
// replaced by fake-claude (no model). "Kill the connector" is SIGKILL to the
// managed connector's exact PID; the app process stays alive.
//
// Run: go test -tags 'acceptance p6one' -count=1 -timeout 30m -v -run '^TestLinklost' ./acceptance/followup

type llWorker struct {
	State           string  `json:"state"`
	SubState        *string `json:"sub_state"`
	Reason          *string `json:"reason"`
	RecoveringSince *string `json:"recovering_since"`
}

func (h *p6RealHost) llWorker(member string) llWorker {
	h.f.t.Helper()
	var doc struct {
		Worker *llWorker `json:"worker"`
	}
	h.f.do(http.MethodGet, "/v1/members/"+member, h.owner, nil).decode(h.f.t, &doc)
	if doc.Worker == nil {
		return llWorker{}
	}
	return *doc.Worker
}

func (w llWorker) idle() bool {
	return w.State == "running" && w.SubState != nil && *w.SubState == "idle"
}

// llConnectorPID is the exact PID of the managed connector the app started for member.
func llConnectorPID(t *testing.T, member string) int {
	t.Helper()
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range dirs {
		cmdline, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err != nil || !strings.Contains(string(cmdline), "connector\x00claude\x00mcp\x00--managed") {
			continue
		}
		environ, err := os.ReadFile(filepath.Join(dir, "environ"))
		if err != nil || !strings.Contains(string(environ), "TEAMUP_MANAGED_MEMBER="+member+"\x00") {
			continue
		}
		pid, err := strconv.Atoi(filepath.Base(dir))
		if err == nil {
			return pid
		}
	}
	return 0
}

func (h *p6RealHost) llKillConnector(member string) time.Time {
	h.f.t.Helper()
	pid := llConnectorPID(h.f.t, member)
	if pid == 0 {
		h.f.t.Fatalf("fixture precondition: the managed connector of %s runs", member)
	}
	at := time.Now()
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		h.f.t.Fatalf("kill connector %d: %v", pid, err)
	}
	return at
}

// llLogCount counts the Interfaces log lines for member in the host's stderr log.
func (h *p6RealHost) llLogCount(member string) int {
	raw, _ := os.ReadFile(filepath.Join(h.f.project, ".teamup", "logs", "plugins", "teamup.session-manager.stderr.log"))
	return strings.Count(string(raw), "Managed link lost for "+member+"; restarting Claude Code.")
}

// llStart creates a running worker with mail delivered quickly.
func (h *p6RealHost) llStart(name string) p6Created {
	h.f.t.Helper()
	c := h.create(name, "sonnet", "medium")
	if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second); cmd.State != "done" {
		h.f.t.Fatalf("fixture precondition: the create ends done: %+v", cmd)
	}
	h.waitState(c.MemberID, "running", 30*time.Second)
	h.f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "5000", "fetch_interval_ms", "2000"))
	if out, code := h.f.reload(); code != 0 {
		h.f.t.Fatalf("fixture precondition: reload settings.json: %d\n%s", code, out)
	}
	h.f.waitFor(30*time.Second, func() bool { return h.llWorker(c.MemberID).idle() }, "the worker running and idle")
	return c
}

// llWatch polls the worker document until stop returns true, returning the
// states in order of first appearance with the time each appeared.
func (h *p6RealHost) llWatch(member string, within time.Duration, stop func(llWorker, []string) bool) (seen []string, at map[string]time.Time, last llWorker) {
	h.f.t.Helper()
	at = map[string]time.Time{}
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		last = h.llWorker(member)
		key := last.State
		if last.SubState != nil {
			key += "/" + *last.SubState
		}
		if _, ok := at[key]; !ok {
			at[key] = time.Now()
			seen = append(seen, key)
		}
		if stop(last, seen) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	h.f.t.Fatalf("worker did not reach the wanted state within %s: states seen %v, last %+v", within, seen, last)
	return
}

func hasState(seen []string, want string) bool {
	for _, s := range seen {
		if s == want {
			return true
		}
	}
	return false
}

// llRecovered watches until the worker has been recovering and is running and
// idle again on a second launch, within the bound.
func (h *p6RealHost) llRecovered(member string, within time.Duration) (seen []string, at map[string]time.Time) {
	h.f.t.Helper()
	seen, at, _ = h.llWatch(member, within, func(w llWorker, seen []string) bool {
		return hasState(seen, "recovering") && w.idle() && len(h.launches()) >= 2
	})
	return seen, at
}

func (h *p6RealHost) llSameConversation(before []p6Launch) {
	h.f.t.Helper()
	after := h.launches()
	if len(after) < 2 {
		h.f.t.Fatalf("the app was started again: %d launches", len(after))
	}
	last := after[len(after)-1]
	if last.Env["TEAMUP_MANAGED_NONCE"] == before[0].Env["TEAMUP_MANAGED_NONCE"] {
		h.f.t.Errorf("a new launch carries a new nonce, got the old one again")
	}
	if last.Env["TEAMUP_MANAGED_SUBJECT"] != before[0].Env["TEAMUP_MANAGED_SUBJECT"] {
		h.f.t.Errorf("the conversation subject is unchanged: %q then %q", before[0].Env["TEAMUP_MANAGED_SUBJECT"], last.Env["TEAMUP_MANAGED_SUBJECT"])
	}
}

// A-1 (L-3, L-6): an idle worker's connector is killed, then a message is sent.
func TestLinklostA1IdleWorkerRestarts(t *testing.T) {
	h := newP6RealHost(t)
	c := h.llStart("ll-a1")
	before := h.launches()
	killed := h.llKillConnector(c.MemberID)
	m := h.f.post(h.f.sender(), h.f.channelID(h.owner), c.MemberID, "ll-a1 after the connector was killed", nil)
	h.llRecovered(c.MemberID, 20*time.Second)
	if took := time.Since(killed); took > 20*time.Second {
		t.Errorf("A-1: recovered %s after the kill, want within 20 s", took)
	}
	h.llSameConversation(before)
	if n := h.llLogCount(c.MemberID); n != 1 {
		t.Errorf("A-1: the host log has the link-lost line %d times, want once", n)
	}
	h.f.waitFor(40*time.Second, func() bool { return landSeen(h.f, m.ID, c.MemberID) }, "A-1: the message sent after the kill is landed and Seen")
}

// A-2 (L-3, L-6): a landing the app accepted but hasn't taken into a turn is
// dropped with the link, and the same batch lands once after recovery.
func TestLinklostA2QueuedLandingRelands(t *testing.T) {
	h := newP6RealHost(t)
	c := h.llStart("ll-a2")
	before := h.launches()
	hold := filepath.Join(h.records, "hold")
	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m := h.f.post(h.f.sender(), h.f.channelID(h.owner), c.MemberID, "ll-a2 held at the app", nil)
	h.waitFrames(1, 40*time.Second)
	h.llKillConnector(c.MemberID)
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	h.llRecovered(c.MemberID, 20*time.Second)
	h.llSameConversation(before)
	h.f.waitFor(40*time.Second, func() bool { return landSeen(h.f, m.ID, c.MemberID) }, "A-2: the held batch lands after recovery and is Seen")
	time.Sleep(8 * time.Second)
	if frames := h.landedFrames(); len(frames) != 2 {
		t.Errorf("A-2: the app received %d landings, want the dropped one and exactly one after recovery", len(frames))
	}
}

// A-3 (L-4): a busy turn isn't cut off; the loss is acted on at the next Idle.
func TestLinklostA3BusyTurnFinishesFirst(t *testing.T) {
	h := newP6RealHost(t)
	c := h.llStart("ll-a3")
	before := h.launches()
	h.f.post(h.f.sender(), h.f.channelID(h.owner), c.MemberID, "ll-a3 (BUSY5) keep the turn open", nil)
	frames := h.waitFrames(1, 40*time.Second)
	turnStart := time.Now()
	_ = frames
	h.f.waitFor(10*time.Second, func() bool {
		w := h.llWorker(c.MemberID)
		return w.State == "running" && w.SubState != nil && *w.SubState == "busy"
	}, "A-3: the worker busy")
	h.llKillConnector(c.MemberID)
	seen, at := h.llRecovered(c.MemberID, 30*time.Second)
	done, _ := filepath.Glob(filepath.Join(h.records, "turn-done-*.json"))
	if len(done) != 1 {
		t.Errorf("A-3: the turn finished %d times, want once (it must not be cut off)", len(done))
	}
	if rec, ok := at["recovering"]; ok && rec.Before(turnStart.Add(4*time.Second)) {
		t.Errorf("A-3: recovering began %s into a 5 s turn: the busy turn was cut off (states %v)", rec.Sub(turnStart).Round(time.Millisecond), seen)
	}
	h.llSameConversation(before)
	m := h.f.post(h.f.sender(), h.f.channelID(h.owner), c.MemberID, "ll-a3 after recovery", nil)
	h.f.waitFor(40*time.Second, func() bool { return landSeen(h.f, m.ID, c.MemberID) }, "A-3: a message lands after recovery")
}

// A-4 (L-1, L-3): the app itself is killed; the connector goes with it. One
// recovery cycle only.
func TestLinklostA4AppKilledOneCycle(t *testing.T) {
	h := newP6RealHost(t)
	c := h.llStart("ll-a4")
	before := h.launches()
	if err := syscall.Kill(before[0].PID, syscall.SIGKILL); err != nil {
		t.Fatalf("kill the app %d: %v", before[0].PID, err)
	}
	h.llRecovered(c.MemberID, 30*time.Second)
	time.Sleep(8 * time.Second)
	after := h.launches()
	if len(after) != 2 {
		t.Errorf("A-4: %d launches after the app was killed, want exactly one more (one Start)", len(after))
	}
	h.llSameConversation(before)
	if w := h.llWorker(c.MemberID); !w.idle() {
		t.Errorf("A-4: the worker is %+v after one cycle, want running and idle", w)
	}
}

// llLaunchTimes are the managed launches' start times, oldest first.
func (h *p6RealHost) llLaunchTimes() []time.Time {
	files, _ := filepath.Glob(filepath.Join(h.records, "launch-*.json"))
	sort.Strings(files)
	var out []time.Time
	for _, file := range files {
		raw, _ := os.ReadFile(file)
		var l struct {
			Env map[string]string `json:"env"`
			At  string            `json:"at"`
		}
		if json.Unmarshal(raw, &l) != nil || l.Env["TEAMUP_MANAGED_MEMBER"] == "" {
			continue
		}
		if at, err := time.Parse(time.RFC3339Nano, l.At); err == nil {
			out = append(out, at)
		}
	}
	return out
}

// llCrashLoop starts a loss, lets the app's connector (or the app) end 1 s
// after every join for 15 s, then lets it stay up, and checks L-5: the warning
// shows whenever the worker is recovering after 5 s from the first loss, the
// backoff grows and never returns to its first delay, and the cycle ends only
// after the worker stayed joined for recovery_warning_ms.
func llCrashLoop(t *testing.T, ttlFile string, start func(h *p6RealHost, c p6Created)) {
	h := newP6RealHostConfigured(t, map[string]any{"recovery_warning_ms": 5000})
	c := h.llStart("ll-a5")
	ttl := filepath.Join(h.records, ttlFile)
	if err := os.WriteFile(ttl, []byte("1000"), 0o600); err != nil {
		t.Fatal(err)
	}
	const warning = "Can't reach Claude Code. Still trying."
	lost := time.Now()
	start(h, c)
	var firstRecovering, firstWarning time.Time
	recoveringLate, warnedLate := 0, 0
	for time.Since(lost) < 15*time.Second {
		w := h.llWorker(c.MemberID)
		if w.State == "recovering" && firstRecovering.IsZero() {
			firstRecovering = time.Now()
		}
		warned := w.Reason != nil && *w.Reason == warning
		if warned && firstWarning.IsZero() {
			firstWarning = time.Now()
		}
		if w.State == "recovering" && time.Since(lost) > 6*time.Second {
			recoveringLate++
			if warned {
				warnedLate++
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if firstRecovering.IsZero() {
		t.Fatalf("A-5: the worker never reached recovering")
	}
	if firstWarning.IsZero() {
		t.Errorf("A-5: no warning within the 15 s run; want it once recovery_warning_ms (5 s) has passed")
	} else if firstWarning.Sub(lost) < 4*time.Second {
		t.Errorf("A-5: the first warning came %v after the loss, before recovery_warning_ms (5 s)", firstWarning.Sub(lost))
	}
	if recoveringLate == 0 {
		t.Errorf("A-5: the worker was never recovering more than 6 s after the loss (each short join restarted the cycle?)")
	}
	if warnedLate != recoveringLate {
		t.Errorf("A-5: after 6 s the warning showed in %d of %d recovering samples; want every one", warnedLate, recoveringLate)
	}
	times := h.llLaunchTimes()
	if len(times) < 3 {
		t.Fatalf("A-5: %d launches in 15 s; the host keeps retrying, want at least 3", len(times))
	}
	var gaps []time.Duration
	for i := 1; i < len(times); i++ {
		gaps = append(gaps, times[i].Sub(times[i-1]))
	}
	for i := 1; i < len(gaps); i++ {
		if gaps[i] < gaps[i-1]-600*time.Millisecond {
			t.Errorf("A-5: the retry gaps %v shrink at gap %d: the backoff must grow and never return to 1 s", gaps, i+1)
		}
	}
	if len(gaps) >= 3 && gaps[len(gaps)-1] < 3*time.Second {
		t.Errorf("A-5: the retry gaps %v are still short after several losses; the backoff must keep growing", gaps)
	}
	if err := os.Remove(ttl); err != nil {
		t.Fatal(err)
	}
	h.f.waitFor(90*time.Second, func() bool {
		w := h.llWorker(c.MemberID)
		return w.idle() && (w.Reason == nil || *w.Reason != warning)
	}, "A-5: once the connector stays up the cycle ends: the warning is gone and the worker is running and idle")
	time.Sleep(8 * time.Second)
	if w := h.llWorker(c.MemberID); !w.idle() || w.Reason != nil || w.RecoveringSince != nil {
		t.Errorf("A-5: after the loop ended the worker is %+v, want running, idle, no warning and no recovering_since", w)
	}
}

// A-5 (L-5, §18): the connector is killed, then ends itself 1 s after every join for 15 s.
func TestLinklostA5ConnectorLossLoop(t *testing.T) {
	llCrashLoop(t, "connector-ttl-ms", func(h *p6RealHost, c p6Created) { h.llKillConnector(c.MemberID) })
}

// A-5b (L-5, the Exited loop the ruling names): the app is killed, then ends
// itself 1 s after every join for 15 s.
func TestLinklostA5bAppExitLoop(t *testing.T) {
	llCrashLoop(t, "app-ttl-ms", func(h *p6RealHost, c p6Created) {
		if err := syscall.Kill(h.launches()[0].PID, syscall.SIGKILL); err != nil {
			t.Fatalf("kill the app: %v", err)
		}
	})
}
