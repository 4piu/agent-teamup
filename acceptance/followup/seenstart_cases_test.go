//go:build acceptance && p62a

package followup

// SEENSTART integration cases A-1 to A-5 (contract implementation/2026-11-03-
// seenstart-seen-at-turn-start-contract-claude.md, frozen at redesign
// ca823551): a message to a managed worker is Seen only when the worker's app
// has taken it into a turn.
//
// Real session-manager host, real core, real managed connector, and the owner's
// installed Claude Code 2.1.x as the managed app. Only inference is controlled:
// the app talks to a loopback Anthropic-compatible provider with a fake key, so
// no real model call is made (the pattern of I-3). A transparent wrapper stands
// in for claude_binary: it logs every frame between the host and the app with
// the time it passed, can hold the app's `started` receipt back by a fixed time
// (the receipt is delayed, never fabricated or dropped), and nothing else.
//
// Scratch folder, own sessions only (AGENTS §7): everything lives under the
// fixture's disposable root; the owner's apps and credentials are untouched.
//
// Run: go test -tags 'acceptance p62a' -count=1 -timeout 30m -run '^TestSeenstart' -v ./acceptance/followup

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const ssClaude = "/usr/bin/claude"

// The wrapper is the only thing standing between the host and the real app.
const ssWrapper = `#!/usr/bin/env python3
import json, os, signal, subprocess, sys, threading, time, ctypes
cfg = json.load(open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "wrapper.json")))
env = dict(os.environ)
env["ANTHROPIC_BASE_URL"] = cfg["base"]
env["ANTHROPIC_API_KEY"] = "sk-ant-seenstart-fake"
def pre():
    ctypes.CDLL("libc.so.6").prctl(1, signal.SIGKILL)
open(cfg["log"] + ".argv", "w").write(json.dumps({"argv": sys.argv[1:], "cwd": os.getcwd(), "env": {k: v for k, v in env.items() if k.startswith(("TEAMUP", "HOME", "ANTHROPIC", "CLAUDE"))}}))
child = subprocess.Popen([cfg["real"]] + sys.argv[1:], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=open(cfg["log"] + ".stderr", "w"), env=env, preexec_fn=pre)
with open(cfg["pid"], "w") as f:
    f.write(str(child.pid))
lock = threading.Lock()
def log(kind, line, **extra):
    rec = {"t": time.time_ns(), "dir": kind, "line": line.decode("utf-8", "replace").rstrip("\n")}
    rec.update(extra)
    with lock, open(cfg["log"], "a") as f:
        f.write(json.dumps(rec) + "\n")
def stdin_pump():
    for line in sys.stdin.buffer:
        log("in", line)
        try:
            child.stdin.write(line); child.stdin.flush()
        except Exception:
            break
    try: child.stdin.close()
    except Exception: pass
threading.Thread(target=stdin_pump, daemon=True).start()
def term(*_):
    try: child.terminate()
    except Exception: pass
signal.signal(signal.SIGTERM, term)
signal.signal(signal.SIGINT, term)
for line in child.stdout:
    native = time.time_ns()
    held = 0
    if b'"command_lifecycle"' in line and b'"state":"started"' in line and os.path.exists(cfg["hold"]):
        try:
            held = int(open(cfg["hold"]).read().strip() or "0")
            os.remove(cfg["hold"])
        except Exception:
            held = 0
        time.sleep(held / 1000.0)
    sys.stdout.buffer.write(line); sys.stdout.buffer.flush()
    log("out", line, native=native, held_ms=held)
sys.exit(child.wait())
`

// ssProvider is the loopback Anthropic-compatible provider. hold() makes the
// next inference block until release(); only inference is controlled.
type ssProvider struct {
	srv      *httptest.Server
	mu       sync.Mutex
	holding  bool
	gate     chan struct{}
	entered  chan struct{}
	requests atomic.Int32
}

func newSSProvider(t *testing.T) *ssProvider {
	p := &ssProvider{}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 8<<20))
		if strings.HasSuffix(r.URL.Path, "/count_tokens") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"input_tokens":1}`)
			return
		}
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/messages") {
			w.WriteHeader(http.StatusOK)
			return
		}
		p.requests.Add(1)
		p.mu.Lock()
		gate, entered := p.gate, p.entered
		if p.holding {
			p.holding = false
		} else {
			gate = nil
		}
		p.mu.Unlock()
		if gate != nil {
			close(entered)
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range []struct{ kind, data string }{
			{"message_start", `{"type":"message_start","message":{"id":"msg_seenstart","type":"message","role":"assistant","model":"claude-haiku-4-5-20251001","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":0}}}`},
			{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
			{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"OK"}}`},
			{"content_block_stop", `{"type":"content_block_stop","index":0}`},
			{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`},
			{"message_stop", `{"type":"message_stop"}`},
		} {
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.kind, ev.data)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
	}))
	t.Cleanup(func() { p.release(); p.srv.Close() })
	return p
}

// hold blocks the next inference request until release.
func (p *ssProvider) hold() {
	p.mu.Lock()
	p.holding, p.gate, p.entered = true, make(chan struct{}), make(chan struct{})
	p.mu.Unlock()
}

func (p *ssProvider) release() {
	p.mu.Lock()
	gate := p.gate
	p.gate = nil
	p.mu.Unlock()
	if gate != nil {
		close(gate)
	}
}

type ssRoom struct {
	*p62Room
	provider *ssProvider
	dir      string
	log      string
	pid      string
	hold     string
	home     string
	member   string
}

func newSSRoom(t *testing.T) *ssRoom {
	t.Helper()
	if _, err := os.Stat(ssClaude); err != nil {
		t.Fatalf("fixture precondition: the owner's installed claude: %v", err)
	}
	provider := newSSProvider(t)
	s := &ssRoom{provider: provider}
	p62RoomHook = func(f *fixture, r *p62Room, section, templates map[string]any) {
		s.dir = filepath.Join(f.root, "ss-claude")
		if err := os.MkdirAll(s.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		s.log, s.pid, s.hold = filepath.Join(s.dir, "frames.jsonl"), filepath.Join(s.dir, "app.pid"), filepath.Join(s.dir, "hold-started-ms")
		cfg, _ := json.Marshal(map[string]string{"real": ssClaude, "base": provider.srv.URL, "log": s.log, "pid": s.pid, "hold": s.hold})
		for name, body := range map[string]string{"claude": ssWrapper, "wrapper.json": string(cfg)} {
			if err := os.WriteFile(filepath.Join(s.dir, name), []byte(body), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		section["claude_binary"] = filepath.Join(s.dir, "claude")
		for _, kv := range f.env {
			if strings.HasPrefix(kv, "HOME=") {
				s.home = strings.TrimPrefix(kv, "HOME=")
			}
		}
	}
	defer func() { p62RoomHook = nil }()
	s.p62Room = newP62Room(t)
	t.Cleanup(func() { provider.release() })
	return s
}

// createClaude makes one managed Claude Code worker and waits for its
// onboarding turn (served by the loopback provider).
func (s *ssRoom) createClaude(name string) string {
	s.f.t.Helper()
	model, effort := "sonnet", "medium"
	if a, ok := s.adapters()["claude-stream-json"]; ok && len(a.Models) > 0 {
		model = a.Models[0].Model
		if len(a.Models[0].Efforts) > 0 {
			effort = a.Models[0].Efforts[0]
		}
	}
	res := s.f.do(http.MethodPost, "/v1/workers", s.owner, map[string]any{"kind": "create", "idempotency_key": "ss-c-" + name, "args": map[string]any{
		"host": s.hostID, "template": "claude-worker", "folder": s.f.project, "model": model, "effort": effort,
		"display_name": name, "description": "", "autocompact": "auto"}})
	if res.Status != http.StatusCreated {
		s.f.t.Fatalf("create %s = %d %s, want 201", name, res.Status, res.Body)
	}
	var c struct {
		MemberID string `json:"member_id"`
		Command  p62Cmd `json:"command"`
	}
	res.decode(s.f.t, &c)
	if cmd := s.waitCmd(c.MemberID, c.Command.CommandID, 200*time.Second); cmd.State != "done" {
		s.f.t.Fatalf("create %s ends done: %+v", name, cmd)
	}
	s.waitIdle(c.MemberID, 120*time.Second)
	s.member = c.MemberID
	return c.MemberID
}

// ---- the wrapper's record ---------------------------------------------------

type ssFrame struct {
	T      int64  `json:"t"`
	Dir    string `json:"dir"`
	Line   string `json:"line"`
	Native int64  `json:"native"`
	Held   int64  `json:"held_ms"`
}

func (s *ssRoom) frames() []ssFrame {
	data, _ := os.ReadFile(s.log)
	var out []ssFrame
	for _, line := range strings.Split(string(data), "\n") {
		var fr ssFrame
		if line != "" && json.Unmarshal([]byte(line), &fr) == nil {
			out = append(out, fr)
		}
	}
	return out
}

// landings are the host's prompts to the app that carry marker, with the
// command UUID the app will report for them.
func (s *ssRoom) landings(marker string) (uuids []string) {
	for _, fr := range s.frames() {
		if fr.Dir != "in" || !strings.Contains(fr.Line, marker) {
			continue
		}
		var in struct {
			UUID string `json:"uuid"`
		}
		if json.Unmarshal([]byte(fr.Line), &in) == nil && in.UUID != "" {
			uuids = append(uuids, in.UUID)
		}
	}
	return
}

// lifecycle returns when the app reported state for uuid, as the host received
// it (the wrapper's forward time), or false.
func (s *ssRoom) lifecycle(uuid, state string) (time.Time, bool) {
	for _, fr := range s.frames() {
		if fr.Dir != "out" || !strings.Contains(fr.Line, `"command_lifecycle"`) || !strings.Contains(fr.Line, uuid) || !strings.Contains(fr.Line, `"state":"`+state+`"`) {
			continue
		}
		return time.Unix(0, fr.T), true
	}
	return time.Time{}, false
}

// transcript counts the user turns in the app's own transcript that carry marker.
func (s *ssRoom) transcript(marker string) int {
	n := 0
	_ = filepath.WalkDir(filepath.Join(s.home, ".claude", "projects"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		data, _ := os.ReadFile(path)
		for _, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, marker) && strings.Contains(line, `"type":"user"`) {
				n++
			}
		}
		return nil
	})
	return n
}

// seenAt is when the room recorded the worker as having Seen the message.
func (s *ssRoom) seenAt(id string) (time.Time, bool) {
	s.f.t.Helper()
	var shown struct {
		ReadState []struct {
			Member string  `json:"member_id"`
			Seen   *string `json:"seen_at"`
		} `json:"read_state"`
	}
	s.f.do(http.MethodGet, "/v1/messages/"+id, s.owner, nil).decode(s.f.t, &shown)
	for _, rs := range shown.ReadState {
		if rs.Member == s.member && rs.Seen != nil {
			at, err := time.Parse(time.RFC3339Nano, *rs.Seen)
			if err != nil {
				s.f.t.Fatalf("seen_at %q: %v", *rs.Seen, err)
			}
			return at, true
		}
	}
	return time.Time{}, false
}

// notSeenFor fails if the message shows Seen at any time within d.
func (s *ssRoom) notSeenFor(id string, d time.Duration, why string) {
	s.f.t.Helper()
	deadline := time.Now().Add(d)
	for {
		if at, ok := s.seenAt(id); ok {
			s.f.t.Fatalf("SEENSTART_PRODUCT_FAILURE: %s: the message %s shows Seen (%s) before the app took it into a turn", why, id, at.Format(time.RFC3339Nano))
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func (s *ssRoom) landed(marker string, atLeast int, within time.Duration, what string) []string {
	s.f.t.Helper()
	var got []string
	s.f.waitFor(within, func() bool { got = s.landings(marker); return len(got) >= atLeast }, what)
	return got
}

func (s *ssRoom) seenWithin(id string, within time.Duration, what string) time.Time {
	s.f.t.Helper()
	var at time.Time
	s.f.waitFor(within, func() bool { var ok bool; at, ok = s.seenAt(id); return ok }, what)
	return at
}

// busy sends first, holds its inference, and returns once the app is
// really running that turn (the provider has the request open).
func (s *ssRoom) busy(marker string) {
	s.f.t.Helper()
	s.provider.hold()
	s.f.post(s.person, s.channel, s.member, "(SS) "+marker+" take this turn and work on it.", nil)
	// The second message must follow while the host still shows the worker idle
	// (its busy state is polled), so it is posted the moment the first lands.
	s.landed(marker, 1, 60*time.Second, "the first message landed in the app")
}

func (s *ssRoom) waitTurnRunning() {
	s.f.t.Helper()
	select {
	case <-s.provider.entered:
	case <-time.After(60 * time.Second):
		s.f.t.Fatalf("the first turn never reached the provider (no native execution to be busy with)")
	}
}

// postSecond sends the message that must land while a turn is running. The
// room hands a steering (urgent) message to a busy Claude Code session.
func (s *ssRoom) postSecond(text string) sentMessage {
	s.f.t.Helper()
	m, err := s.f.postPriority(s.person, s.channel, s.member, text, nil, "")
	if err != nil {
		s.f.t.Fatal(err)
	}
	return m
}

// A-1: a normal message to an idle worker. The app's `started` receipt reaches
// the host 1.5 s after the app emitted it, so a Seen recorded at landing time
// is earlier than the receipt and shows.
func TestSeenstartA1ClaudeIdle(t *testing.T) {
	s := newSSRoom(t)
	s.createClaude("ss-a1")
	if err := os.WriteFile(s.hold, []byte("1500"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := s.f.post(s.person, s.channel, s.member, "(SS-A1) hello", nil)
	uuids := s.landed("SS-A1", 1, 60*time.Second, "the message landed in the app")
	var started time.Time
	s.f.waitFor(60*time.Second, func() bool { var ok bool; started, ok = s.lifecycle(uuids[0], "started"); return ok }, "the app's started receipt reached the host")
	seen := s.seenWithin(m.ID, 30*time.Second, "the room shows Seen")
	if seen.Truncate(time.Millisecond).Before(started.Truncate(time.Millisecond)) {
		t.Fatalf("SEENSTART_PRODUCT_FAILURE: Seen at %s is earlier than the app's take-in receipt at %s (held back %d ms)", seen.Format(time.RFC3339Nano), started.Format(time.RFC3339Nano), 1500)
	}
	if n := s.transcript("SS-A1"); n != 1 {
		t.Errorf("the message appears %d times in the conversation, want once", n)
	}
	if n := len(s.landings("SS-A1")); n != 1 {
		t.Errorf("the host landed the message %d times, want once", n)
	}
}

// A-2: a second message behind a running turn has no Seen until the app starts it.
func TestSeenstartA2ClaudeBusy(t *testing.T) {
	s := newSSRoom(t)
	s.createClaude("ss-a2")
	s.busy("SS-A2-FIRST")
	m2 := s.postSecond("(SS-A2) second message")
	s.waitTurnRunning()
	uuids := s.landed("SS-A2) second", 1, 60*time.Second, "the second message landed in the app while the first turn runs")
	s.f.waitFor(30*time.Second, func() bool { _, ok := s.lifecycle(uuids[0], "queued"); return ok }, "the app queued the second message")
	s.notSeenFor(m2.ID, 4*time.Second, "while the first turn is still running")
	if _, ok := s.lifecycle(uuids[0], "started"); ok {
		t.Fatalf("fixture precondition: the second message must not have started while the first turn is held")
	}
	s.provider.release()
	var started time.Time
	s.f.waitFor(60*time.Second, func() bool { var ok bool; started, ok = s.lifecycle(uuids[0], "started"); return ok }, "the app started the second message after the first turn ended")
	seen := s.seenWithin(m2.ID, 30*time.Second, "the second message shows Seen after its start")
	if seen.Truncate(time.Millisecond).Before(started.Truncate(time.Millisecond)) {
		t.Fatalf("SEENSTART_PRODUCT_FAILURE: Seen at %s is earlier than the app's start at %s", seen.Format(time.RFC3339Nano), started.Format(time.RFC3339Nano))
	}
}

// A-3: the app process is killed with a message queued behind a running turn.
func TestSeenstartA3ClaudeKilled(t *testing.T) {
	s := newSSRoom(t)
	s.createClaude("ss-a3")
	s.busy("SS-A3-FIRST")
	m2 := s.postSecond("(SS-A3) second message")
	uuids := s.landed("SS-A3) second", 1, 60*time.Second, "the second message landed in the app")
	s.f.waitFor(30*time.Second, func() bool { _, ok := s.lifecycle(uuids[0], "queued"); return ok }, "the app queued the second message")
	pid := s.appPID()
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("fixture: kill the app %d: %v", pid, err)
	}
	s.provider.release()
	s.notSeenFor(m2.ID, 4*time.Second, "while the worker is down")
	s.f.waitFor(240*time.Second, func() bool {
		state, sub, _ := s.worker(s.member)
		return state == "running" && sub == "idle"
	}, "the worker recovered to running idle")
	seen := s.seenWithin(m2.ID, 120*time.Second, "after recovery the message is Seen")
	// the take-in that Seen follows is a start of the message after the kill
	var started time.Time
	for _, u := range s.landings("SS-A3) second") {
		if at, ok := s.lifecycle(u, "started"); ok && at.After(started) {
			started = at
		}
	}
	if started.IsZero() || seen.Truncate(time.Millisecond).Before(started.Truncate(time.Millisecond)) {
		t.Fatalf("SEENSTART_PRODUCT_FAILURE: Seen at %s is not after a start of the message (latest start %v)", seen.Format(time.RFC3339Nano), started)
	}
	if n := s.transcript("SS-A3) second"); n != 1 {
		t.Errorf("after recovery the message appears %d times in the conversation, want once", n)
	}
}

// A-4: the person stops the worker with a landing queued and not started.
func TestSeenstartA4ClaudeStopped(t *testing.T) {
	s := newSSRoom(t)
	s.createClaude("ss-a4")
	// The landing is written to the app but the host has no start receipt: the
	// wrapper holds the app's receipt for 20 s (it is delayed, never faked).
	if err := os.WriteFile(s.hold, []byte("20000"), 0o600); err != nil {
		t.Fatal(err)
	}
	m2 := s.postSecond("(SS-A4) second message")
	uuids := s.landed("SS-A4) second", 1, 60*time.Second, "the message landed in the app")
	_ = uuids
	s.f.waitFor(30*time.Second, func() bool { _, ok := s.lifecycle(uuids[0], "queued"); return ok }, "the app queued the second message")
	if c := s.run(s.member, "stop", nil, 90*time.Second); c.State != "done" {
		t.Fatalf("stop: %+v", c)
	}
	s.f.waitFor(60*time.Second, func() bool { st, _, _ := s.worker(s.member); return st == "stopped" }, "worker stopped")
	s.provider.release()
	s.notSeenFor(m2.ID, 4*time.Second, "while the worker is stopped")
	if c := s.run(s.member, "start", nil, 120*time.Second); c.State != "done" {
		t.Fatalf("start: %+v", c)
	}
	s.waitIdle(s.member, 120*time.Second)
	seen := s.seenWithin(m2.ID, 120*time.Second, "after Start the message is Seen")
	var started time.Time
	for _, u := range s.landings("SS-A4) second") {
		if at, ok := s.lifecycle(u, "started"); ok && at.After(started) {
			started = at
		}
	}
	if started.IsZero() || seen.Truncate(time.Millisecond).Before(started.Truncate(time.Millisecond)) {
		t.Fatalf("SEENSTART_PRODUCT_FAILURE: Seen at %s is not after a start of the message (latest start %v)", seen.Format(time.RFC3339Nano), started)
	}
	if n := s.transcript("SS-A4) second"); n < 1 {
		t.Errorf("the message never reached the conversation after Start")
	}
}

// A-5: the host restarts with a landing in flight.
func TestSeenstartA5ClaudeHostRestart(t *testing.T) {
	s := newSSRoom(t)
	s.createClaude("ss-a5")
	// The landing is written to the app but the host has no start receipt: the
	// wrapper holds the app's receipt for 20 s (it is delayed, never faked).
	if err := os.WriteFile(s.hold, []byte("20000"), 0o600); err != nil {
		t.Fatal(err)
	}
	m2 := s.postSecond("(SS-A5) second message")
	uuids := s.landed("SS-A5) second", 1, 60*time.Second, "the message landed in the app")
	_ = uuids
	s.f.waitFor(30*time.Second, func() bool { _, ok := s.lifecycle(uuids[0], "queued"); return ok }, "the app queued the second message")
	s.notSeenFor(m2.ID, 2*time.Second, "before the host restarts (the app has not reported taking it in)")
	hosts := p62Processes(s.f.root, "teamup-session-manager")
	if len(hosts) == 0 {
		t.Fatalf("fixture precondition: find the session-manager process under %s", s.f.root)
	}
	for _, h := range hosts {
		pidText, _, _ := strings.Cut(h, " ")
		var pid int
		fmt.Sscanf(pidText, "%d", &pid)
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	s.provider.release()
	s.f.waitFor(240*time.Second, func() bool {
		state, sub, _ := s.worker(s.member)
		return state == "running" && sub == "idle" && len(p62Processes(s.f.root, "teamup-session-manager")) > 0
	}, "the worker back running idle after the host restarted, with no action")
	s.landed("SS-A5) second", 2, 120*time.Second, "SEENSTART_PRODUCT_FAILURE: after the restart the message lands again")
	s.seenWithin(m2.ID, 120*time.Second, "the message shows Seen")
	if n := s.transcript("SS-A5) second"); n < 1 {
		t.Errorf("the message never reached the conversation after the restart")
	}
}

// appPID is the real app process the wrapper started.
func (s *ssRoom) appPID() int {
	s.f.t.Helper()
	data, err := os.ReadFile(s.pid)
	if err != nil {
		s.f.t.Fatalf("fixture: the wrapper recorded no app pid: %v", err)
	}
	var pid int
	fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &pid)
	if pid <= 0 {
		s.f.t.Fatalf("fixture: bad app pid %q", data)
	}
	// a kill of the pid file's process, never of anything else
	if out, err := exec.Command("ps", "-o", "comm=", "-p", fmt.Sprint(pid)).Output(); err != nil || !strings.Contains(string(out), "claude") {
		s.f.t.Fatalf("fixture: pid %d is not the claude app: %q %v", pid, out, err)
	}
	return pid
}
