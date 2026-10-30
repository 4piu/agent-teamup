//go:build linux && p4eown

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/copilot"
	"github.com/4piu/agent-teamup/internal/project"
)

// Tester-owned slice cases. Oracles: interfaces/p4e-own.yaml at dev-notes
// 42938c9. Existing real-core harness only; no Copilot app, SDK or model.
const p4eSubject = "44444444-4444-4444-8444-444444444444"
const p4eOldVersion = "The Teamup extension for Copilot is out of date. Run `teamup-core connector copilot install` in this project again."
const p4eCapacity = "Copilot accepts at most 196608 bytes per batch; batches are split to fit."

type p4ePeer struct {
	t       *testing.T
	cmd     *exec.Cmd
	in      io.WriteCloser
	frames  chan copilotBridgeFrame
	done    chan struct{}
	stderr  *codexWakeTraceBuffer
	serial  int
	pending []copilotBridgeFrame
}

func p4eStart(t *testing.T, h *runtimeHarness, path string, version int) *p4ePeer {
	t.Helper()
	selected, err := project.Discover(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	cmd := h.command(path, nil, "connector", "copilot", "bridge")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	p := &p4ePeer{t: t, cmd: cmd, in: in, frames: make(chan copilotBridgeFrame, 128), done: make(chan struct{}), stderr: &codexWakeTraceBuffer{}}
	cmd.Stderr = p.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		s := bufio.NewScanner(out)
		s.Buffer(make([]byte, 65536), 17<<20)
		for s.Scan() {
			var f copilotBridgeFrame
			if json.Unmarshal(s.Bytes(), &f) == nil {
				p.frames <- f
			}
		}
		close(p.frames)
	}()
	go func() { _ = cmd.Wait(); close(p.done) }()
	t.Cleanup(func() {
		_ = in.Close()
		select {
		case <-p.done:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-p.done
		}
		if t.Failed() {
			t.Logf("connector stderr: %s", p.stderr.snapshot())
		}
	})
	root, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	p.write(map[string]any{"version": version, "kind": "hello", "payload": map[string]any{"session_id": p4eSubject, "project_root": root, "extension_pid": os.Getpid(), "expected_room_id": selected.Binding.ProjectID, "child_generation": 1}})
	return p
}
func (p *p4ePeer) write(v any) {
	p.t.Helper()
	b, e := json.Marshal(v)
	if e != nil {
		p.t.Fatal(e)
	}
	if _, e = fmt.Fprintln(p.in, string(b)); e != nil {
		p.t.Fatal(e)
	}
}
func (p *p4ePeer) read(d time.Duration) copilotBridgeFrame {
	p.t.Helper()
	select {
	case f, ok := <-p.frames:
		if !ok {
			p.t.Fatalf("P4e bridge closed; stderr=%s", p.stderr.snapshot())
		}
		if f.Version != 2 {
			p.t.Fatalf("frame version=%d want2", f.Version)
		}
		return f
	case <-time.After(d):
		p.t.Fatalf("no bridge frame in %s; stderr=%s", d, p.stderr.snapshot())
	}
	return copilotBridgeFrame{}
}
func (p *p4ePeer) call(method string, payload any) copilotBridgeFrame {
	p.t.Helper()
	p.serial++
	id := fmt.Sprintf("p4e-%d", p.serial)
	p.write(map[string]any{"version": 2, "kind": "request", "id": id, "method": method, "payload": payload})
	for {
		f := p.read(10 * time.Second)
		if f.Kind == "response" && f.ID == id {
			if f.Error != nil {
				p.t.Fatalf("%s: %+v", method, f.Error)
			}
			return f
		}
		if f.Method == "mail.land" || f.Method == "mailbox.wake" {
			p.pending = append(p.pending, f)
		}
	}
}
func (p *p4ePeer) kill() {
	p.t.Helper()
	if err := p.cmd.Process.Kill(); err != nil {
		p.t.Fatal(err)
	}
	<-p.done
}

type p4eRoom struct {
	t                     *testing.T
	h                     *runtimeHarness
	path, member, channel string
	p                     *p4ePeer
}

func p4eRoomStart(t *testing.T, delay int64, capacity bool) *p4eRoom {
	t.Helper()
	h := newRuntimeHarness(t)
	h.env = append(h.env, "TEAMUP_TEST_IDLE_TIMEOUT=10m")
	path := h.newProject(t, "p4e-own")
	h.deferDown(t, path)
	setConfigInt(t, path, "normal_delay_ms", delay)
	setConfigInt(t, path, "fetch_interval_ms", 2000)
	if capacity {
		setConfigInt(t, path, "max_tool_result_bytes", 262144)
		setConfigInt(t, path, "max_message_bytes", 32768)
		setConfigInt(t, path, "land_message_bytes", 32768)
		setConfigInt(t, path, "land_batch_bytes", 262144)
	}
	h.mustRun(t, path, "server", "up", "-d")
	r := &p4eRoom{t: t, h: h, path: path}
	r.resume()
	r.channel = blackboxChannelID(t, h, path, "global")
	return r
}
func (r *p4eRoom) resume() {
	r.t.Helper()
	p := p4eStart(r.t, r.h, r.path, 2)
	r.p = p
	f := p.read(5 * time.Second)
	if f.Kind != "event" || f.Method != "bridge.ready" {
		r.t.Fatalf("expected v2 bridge.ready: %+v", f)
	}
	f = p.call("chat.join", map[string]any{"idempotency_key": "p4e-join"})
	var v map[string]any
	if json.Unmarshal(f.Payload, &v) != nil || v["outcome"] != "joined_ready" {
		r.t.Fatalf("join=%s", f.Payload)
	}
	member, _ := v["member_id"].(string)
	if member == "" {
		r.t.Fatal("join missing member_id")
	}
	if r.member != "" && member != r.member {
		r.t.Fatalf("restart changed member %s→%s", r.member, member)
	}
	r.member = member
}
func (r *p4eRoom) send(text, priority string) string {
	r.t.Helper()
	args := []string{"chat", "send", "--channel", r.channel, "--to", r.member, "--text", text, "--json"}
	if priority != "" {
		args = append(args, "--priority", priority)
	}
	return decodeBlackboxAdmission(r.t, r.h.mustRun(r.t, r.path, args...), r.member).Message.ID
}

type p4eLand struct {
	BatchID string `json:"batch_id"`
	Prompt  string `json:"prompt"`
}

func (r *p4eRoom) land(d time.Duration) p4eLand {
	r.t.Helper()
	deadline := time.Now().Add(d)
	for {
		var f copilotBridgeFrame
		if len(r.p.pending) > 0 {
			f = r.p.pending[0]
			r.p.pending = r.p.pending[1:]
		} else {
			f = r.p.read(time.Until(deadline))
		}
		if f.Method == "mailbox.wake" {
			r.t.Fatalf("removed mailbox.wake received: %s", f.Payload)
		}
		if f.Method != "mail.land" {
			continue
		}
		var raw map[string]json.RawMessage
		var l p4eLand
		if f.Kind != "event" || f.ID != "" || f.Error != nil || json.Unmarshal(f.Payload, &raw) != nil || len(raw) != 2 || json.Unmarshal(f.Payload, &l) != nil || !regexp.MustCompile(`^bat_[0-9a-z]{26}$`).MatchString(l.BatchID) || l.Prompt == "" {
			r.t.Fatalf("invalid mail.land envelope/payload: %+v", f)
		}
		r.t.Logf("land batch=%s bytes=%d", l.BatchID, len(l.Prompt))
		return l
	}
}
func (r *p4eRoom) result(l p4eLand, outcome, reason string) {
	v := map[string]string{"batch_id": l.BatchID, "outcome": outcome}
	if outcome == "refused" {
		v["reason"] = reason
	}
	r.p.write(map[string]any{"version": 2, "kind": "event", "method": "mail.land_result", "payload": v})
}
func (r *p4eRoom) seen(id string, want bool) {
	r.t.Helper()
	end := time.Now().Add(5 * time.Second)
	for {
		state, got := blackboxSeen(r.t, r.h, r.path, id, r.member)
		if state == "acknowledged" {
			r.t.Fatal("landing acknowledged mail")
		}
		if got == want {
			return
		}
		if time.Now().After(end) {
			r.t.Fatalf("Seen=%v want%v", got, want)
		}
		time.Sleep(30 * time.Millisecond)
	}
}
func (r *p4eRoom) quiet(d time.Duration) {
	r.t.Helper()
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case f, ok := <-r.p.frames:
			if !ok {
				r.t.Fatal("bridge closed")
			}
			if f.Method == "mail.land" || f.Method == "mailbox.wake" {
				r.t.Fatalf("extra landing: %s", f.Payload)
			}
		case <-timer.C:
			return
		}
	}
}
func TestP4eOwnC1NormalBatch(t *testing.T) {
	r := p4eRoomStart(t, 5000, false)
	start := time.Now()
	a := r.send("p4e-first", "")
	time.Sleep(2 * time.Second)
	b := r.send("p4e-second", "")
	l := r.land(8 * time.Second)
	if d := time.Since(start); d < 4*time.Second || d > 6*time.Second {
		t.Errorf("normal delay=%s want5s±1s", d)
	}
	i, j := strings.Index(l.Prompt, "p4e-first"), strings.Index(l.Prompt, "p4e-second")
	if i < 0 || j <= i || !strings.Contains(l.Prompt, a) || !strings.Contains(l.Prompt, b) {
		t.Fatalf("not ordered whole-message batch: %q", l.Prompt)
	}
	r.seen(a, false)
	r.seen(b, false)
	r.result(l, "accepted", "")
	r.seen(a, true)
	r.seen(b, true)
	r.quiet(time.Second)
}
func TestP4eOwnC3UrgentFlush(t *testing.T) {
	r := p4eRoomStart(t, 60000, false)
	a := r.send("p4e-waiting", "")
	start := time.Now()
	b := r.send("p4e-urgent", "urgent")
	l := r.land(2 * time.Second)
	if d := time.Since(start); d >= time.Second {
		t.Errorf("urgent delay=%s want<1s", d)
	}
	if !strings.Contains(l.Prompt, a) || !strings.Contains(l.Prompt, b) {
		t.Fatalf("urgent omitted waiting mail: %q", l.Prompt)
	}
	r.result(l, "accepted", "")
	r.seen(a, true)
	r.seen(b, true)
	r.quiet(time.Second)
}
func TestP4eOwnC7RestartWaiting(t *testing.T) {
	r := p4eRoomStart(t, 5000, false)
	a := r.send("p4e-restart-waiting", "")
	r.p.kill()
	r.resume()
	l := r.land(9 * time.Second)
	if strings.Count(l.Prompt, a) != 1 {
		t.Fatalf("waiting mail missing/duplicated: %q", l.Prompt)
	}
	r.result(l, "accepted", "")
	r.seen(a, true)
	r.quiet(time.Second)
}
func TestP4eOwnC8RestartInFlightNewID(t *testing.T) {
	r := p4eRoomStart(t, 0, false)
	a := r.send("p4e-restart-in-flight", "")
	first := r.land(5 * time.Second)
	r.seen(a, false)
	r.p.kill()
	r.resume()
	next := r.land(8 * time.Second)
	if first.BatchID == next.BatchID || strings.Count(next.Prompt, a) != 1 {
		t.Fatalf("ReplayNewID mismatch: %+v→%+v", first, next)
	}
	r.result(next, "accepted", "")
	r.seen(a, true)
	r.quiet(time.Second)
}
func TestP4eOwnVersion1Refusal(t *testing.T) {
	h := newRuntimeHarness(t)
	path := h.newProject(t, "p4e-old-extension")
	h.deferDown(t, path)
	p := p4eStart(t, h, path, 1)
	_ = p.in.Close()
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Fatal("v1 hello did not exit")
	}
	if p.cmd.ProcessState.ExitCode() != 1 {
		t.Errorf("exit=%d want1", p.cmd.ProcessState.ExitCode())
	}
	for f := range p.frames {
		t.Errorf("v1 refusal must send nothing, got %+v", f)
	}
	if !strings.Contains(p.stderr.snapshot(), p4eOldVersion) {
		t.Errorf("missing exact version diagnostic: %s", p.stderr.snapshot())
	}
}
func TestP4eOwnRefusedOutcomeText(t *testing.T) {
	r := p4eRoomStart(t, 0, false)
	id := r.send("p4e-refuse", "")
	l := r.land(5 * time.Second)
	r.result(l, "refused", "fixture denied")
	want := "Copilot didn't accept the mail: fixture denied."
	file := filepath.Join(r.path, ".teamup", "logs", "connectors", r.member+".log")
	end := time.Now().Add(5 * time.Second)
	for {
		b, _ := os.ReadFile(file)
		if strings.Contains(string(b), want) && strings.Contains(r.p.stderr.snapshot(), want) {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("diagnostic missing from file/stderr: file=%q stderr=%q", b, r.p.stderr.snapshot())
		}
		time.Sleep(30 * time.Millisecond)
	}
	r.seen(id, false)
}
func TestP4eOwnCapacityAndRoute(t *testing.T) {
	r := p4eRoomStart(t, 60000, true)
	var ids []string
	for i := 0; i < 10; i++ {
		priority := ""
		if i == 9 {
			priority = "urgent"
		}
		ids = append(ids, r.send(fmt.Sprintf("p4e-cap-%02d ", i)+strings.Repeat("x", 24000), priority))
	}
	// R-28/R-29/DT-37, Alice msg_s8bhfaaazqj3c5wh05h93dccv4:
	// accepted advances the fixed window; counted mail is not re-landed.
	l := r.land(5 * time.Second)
	// Copilot's interface defines EncodedSize as UTF-8 prompt bytes.
	if len(l.Prompt) > 196608 {
		t.Fatalf("capacity exceeded: %d bytes", len(l.Prompt))
	}
	shown := map[string]bool{}
	for i, id := range ids {
		if strings.Contains(l.Prompt, id) {
			whole := fmt.Sprintf("p4e-cap-%02d ", i) + strings.Repeat("x", 24000)
			if strings.Count(l.Prompt, id) != 1 || !strings.Contains(l.Prompt, whole) {
				t.Fatalf("message %s is duplicated or not shown whole", id)
			}
			shown[id] = true
		}
		r.seen(id, false)
	}
	k := len(ids) - len(shown)
	if len(shown) == 0 || k == 0 || !shown[ids[len(ids)-1]] {
		t.Fatalf("expected newest urgent message shown and older overflow counted: shown=%v", shown)
	}
	wantCount := fmt.Sprintf("%d earlier messages are waiting. Read them with the inbox tool.", k)
	if k == 1 {
		wantCount = "1 earlier message is waiting. Read it with the inbox tool."
	}
	countLines := regexp.MustCompile(`(?m)^.*messages?(?: \([0-9]+ urgent\))? (?:is|are) waiting\. Read (?:it|them) with the inbox tool\.$`).FindAllString(l.Prompt, -1)
	if len(countLines) != 1 || countLines[0] != wantCount {
		t.Fatalf("R-29/DT-30 count line=%q want %q (shown=%d counted=%d)", countLines, wantCount, len(shown), k)
	}
	r.result(l, "accepted", "")
	// Wait for the accepted handover before checking that counted IDs stay unread.
	for _, id := range ids {
		if shown[id] {
			r.seen(id, true)
		}
	}
	for _, id := range ids {
		if !shown[id] {
			r.seen(id, false)
		}
	}
	r.quiet(2500 * time.Millisecond)
	file := filepath.Join(r.path, ".teamup", "logs", "connectors", r.member+".log")
	end := time.Now().Add(5 * time.Second)
	for {
		log, _ := os.ReadFile(file)
		if strings.Contains(string(log), p4eCapacity) && strings.Contains(r.p.stderr.snapshot(), p4eCapacity) {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("exact capacity diagnostic missing from file/stderr: file=%q stderr=%q", log, r.p.stderr.snapshot())
		}
		time.Sleep(30 * time.Millisecond)
	}
	status := r.p.call("chat.status", map[string]any{})
	text := string(status.Payload)
	if !strings.Contains(text, p4eCapacity) {
		t.Errorf("status lacks exact capacity diagnostic: %s", text)
	}
	ev := copilot.Evidence()
	found := false
	for _, route := range ev.NativeRoutes {
		if route.Route == "copilot/enqueue" && route.SuccessBoundary == "Mail is queued in Copilot with session.send; the extension reports when Copilot takes it." {
			found = true
		}
	}
	if !found {
		t.Errorf("diagnostics_route mismatch: %+v", ev.NativeRoutes)
	}
}
