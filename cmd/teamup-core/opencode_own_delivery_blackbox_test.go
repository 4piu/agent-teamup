//go:build linux && opencode_own_delivery

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
)

// A fake plugin peer drives the real connector and room without an OpenCode
// process. Run with go test -tags opencode_own_delivery -count=1 -timeout 15m
// -run '^TestOpenCodeOwn(Delivery|Plugin)' -v ./cmd/teamup-core ./opencodebootstrap.

type opencodeOwnRoom struct {
	t                     *testing.T
	h                     *runtimeHarness
	path, member, channel string
	peer                  *openCodeBridge
	stderr                *codexWakeTraceBuffer
}
type opencodeOwnLanding struct {
	BatchID  string `json:"batch_id"`
	Prompt   string `json:"prompt"`
	Delivery string `json:"delivery"`
}

var opencodeOwnBatch = regexp.MustCompile(`^bat_[0-9a-z]{26}$`)

func newOpenCodeOwnRoom(t *testing.T, delay int64) *opencodeOwnRoom {
	t.Helper()
	h := newRuntimeHarness(t)
	h.env = append(h.env, "TEAMUP_TEST_IDLE_TIMEOUT=10m")
	path := h.newProject(t, "opencode-own")
	h.deferDown(t, path)
	setConfigInt(t, path, "normal_delay_ms", delay)
	setConfigInt(t, path, "fetch_interval_ms", 2000)
	selected, err := project.Discover(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	peer, stderr := startOpenCodeOwnBridge(t, h, path, "ses_ownapp0123456789abcdefghijkl", selected.Binding.ProjectID)
	joined, why := callOpenCodeFixture(peer, "chat.join", `{"idempotency_key":"opencode-own-join"}`)
	if why != "" || joined["outcome"] != "joined_ready" {
		t.Fatalf("setup: join=%v %q", joined, why)
	}
	member, _ := joined["member_id"].(string)
	if member == "" {
		t.Fatal("setup: missing member")
	}
	r := &opencodeOwnRoom{t, h, path, member, blackboxChannelID(t, h, path, "global"), peer, stderr}
	r.signal("idle")
	return r
}
func (r *opencodeOwnRoom) signal(kind string) {
	r.t.Helper()
	_, why := callOpenCodeFixture(r.peer, "session.signal", fmt.Sprintf(`{"kind":%q}`, kind))
	if why != "" {
		r.t.Fatalf("setup: signal: %s", why)
	}
}
func (r *opencodeOwnRoom) send(text, priority string) string {
	r.t.Helper()
	args := []string{"send", "--channel", r.channel, "--to", r.member, "--text", text, "--json"}
	if priority != "" {
		args = append(args, "--priority", priority)
	}
	return decodeBlackboxAdmission(r.t, r.h.mustRun(r.t, r.path, args...), r.member).Message.ID
}
func (r *opencodeOwnRoom) land(within time.Duration) opencodeOwnLanding {
	r.t.Helper()
	timer := time.NewTimer(within)
	defer timer.Stop()
	for {
		select {
		case line, ok := <-r.peer.lines:
			if !ok {
				r.t.Fatal("connector closed before mail.land")
			}
			var f copilotBridgeFrame
			if err := json.Unmarshal([]byte(line), &f); err != nil {
				r.t.Fatal(err)
			}
			if f.Method == "mailbox.wake" {
				r.t.Fatalf("the stream must omit mailbox.wake, received %s", line)
			}
			if f.Method != "mail.land" {
				continue
			}
			var raw map[string]json.RawMessage
			if json.Unmarshal(f.Payload, &raw) != nil || len(raw) != 3 {
				r.t.Fatalf("mail.land interface fields: %s", line)
			}
			var p opencodeOwnLanding
			if json.Unmarshal(f.Payload, &p) != nil || !opencodeOwnBatch.MatchString(p.BatchID) || p.Prompt == "" || (p.Delivery != "queue" && p.Delivery != "steer") {
				r.t.Fatalf("invalid mail.land: %s", line)
			}
			if f.Version != 1 || f.Kind != "event" || f.ID != "" || f.Error != nil {
				r.t.Fatalf("invalid land envelope: %s", line)
			}
			if !strings.Contains(p.Prompt, "batch "+p.BatchID) {
				r.t.Errorf("formatted prompt omits stable batch: %q", p.Prompt)
			}
			r.t.Logf("mail.land batch=%s delivery=%s bytes=%d", p.BatchID, p.Delivery, len(p.Prompt))
			return p
		case <-timer.C:
			r.t.Fatalf("no mail.land within %s", within)
		}
	}
}
func (r *opencodeOwnRoom) result(p opencodeOwnLanding, outcome, reason string) {
	r.t.Helper()
	payload := map[string]string{"batch_id": p.BatchID, "outcome": outcome}
	if outcome == "refused" {
		payload["reason"] = reason
	}
	b, _ := json.Marshal(map[string]any{"version": 1, "kind": "event", "method": "mail.land_result", "payload": payload})
	r.peer.write(string(b))
}
func (r *opencodeOwnRoom) seen(id string, want bool) {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		seen := blackboxSeen(r.t, r.h, r.path, id, r.member)
		if seen == want {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("Seen=%v want%v", seen, want)
		}
		time.Sleep(30 * time.Millisecond)
	}
}
func (r *opencodeOwnRoom) quiet(d time.Duration) {
	r.t.Helper()
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case line, ok := <-r.peer.lines:
			if !ok {
				r.t.Fatal("connector closed")
			}
			if strings.Contains(line, `"mail.land"`) || strings.Contains(line, `"mailbox.wake"`) {
				r.t.Fatalf("unexpected additional handover: %s", line)
			}
		case <-timer.C:
			return
		}
	}
}
func TestOpenCodeOwnDeliveryAcceptsIdleBatchAndMarksSeen(t *testing.T) {
	r := newOpenCodeOwnRoom(t, 5000)
	start := time.Now()
	a := r.send("opencode-first", "")
	time.Sleep(2 * time.Second)
	b := r.send("opencode-second", "")
	p := r.land(10 * time.Second)
	if elapsed := time.Since(start); elapsed < 4*time.Second || elapsed > 7*time.Second {
		t.Errorf("batch delay=%s, want5s±1s", elapsed)
	}
	i, j := strings.Index(p.Prompt, "opencode-first"), strings.Index(p.Prompt, "opencode-second")
	if i < 0 || j < i || p.Delivery != "queue" {
		t.Errorf("not one ordered normal batch: %+v", p)
	}
	r.seen(a, false)
	r.seen(b, false)
	r.result(p, "accepted", "")
	r.seen(a, true)
	r.seen(b, true)
	r.quiet(time.Second)
}
func TestOpenCodeOwnDeliveryBusyDelivery(t *testing.T) {
	for _, c := range []struct{ priority, delivery string }{{"normal", "queue"}, {"urgent", "steer"}} {
		t.Run(c.priority, func(t *testing.T) {
			r := newOpenCodeOwnRoom(t, 0)
			r.signal("working")
			id := r.send("busy-"+c.priority, c.priority)
			p := r.land(5 * time.Second)
			if p.Delivery != c.delivery {
				t.Errorf("delivery=%q want%q", p.Delivery, c.delivery)
			}
			r.result(p, "accepted", "")
			r.seen(id, true)
		})
	}
}
func TestOpenCodeOwnDeliveryUncertain35SecondsSameBatch(t *testing.T) {
	r := newOpenCodeOwnRoom(t, 0)
	id := r.send("opencode-uncertain", "")
	a := r.land(5 * time.Second)
	start := time.Now()
	r.seen(id, false)
	// The peer received the landing but its result was lost; keep the actor idle.
	b := r.land(40 * time.Second)
	elapsed := time.Since(start)
	if elapsed < 34*time.Second || elapsed > 38*time.Second {
		t.Errorf("retry after%s, want35s", elapsed)
	}
	if a.BatchID != b.BatchID || a.Delivery != b.Delivery || !strings.Contains(b.Prompt, "opencode-uncertain") {
		t.Fatalf("uncertain replay changed batch identity, delivery or message: %#v => %#v", a, b)
	} // §4.2 re-renders the stored batch and increments attempt; prompt bytes may change.
	r.result(b, "accepted", "")
	r.seen(id, true)
	r.quiet(time.Second)
}
func TestOpenCodeOwnDeliveryRefusedDiagnosticsNewestTen(t *testing.T) {
	r := newOpenCodeOwnRoom(t, 0)
	var texts []string
	var ids []string
	var lastRefused opencodeOwnLanding
	for i := 0; i < 12; i++ {
		id := r.send(fmt.Sprintf("refusal-%02d", i), "")
		ids = append(ids, id)
		p := r.land(5 * time.Second)
		lastRefused = p
		reason := fmt.Sprintf("fixture refusal %02d", i)
		r.result(p, "refused", reason)
		want := "OpenCode didn't accept the mail: " + reason + "."
		texts = append(texts, want)
		file := filepath.Join(r.path, ".teamup", "logs", "connectors", r.member+".log")
		deadline := time.Now().Add(5 * time.Second)
		for {
			data, _ := os.ReadFile(file)
			if strings.Contains(string(data), want) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("missing §5 diagnostic %q in %s: %s", want, file, data)
			}
			time.Sleep(20 * time.Millisecond)
		}
		r.seen(id, false)
		if !strings.Contains(r.stderr.snapshot(), want) {
			t.Errorf("§5 stderr missing diagnostic: %q", want)
		}
	}
	file := filepath.Join(r.path, ".teamup", "logs", "connectors", r.member+".log")
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("diagnostic file mode=%v", info.Mode().Perm())
	}
	data, _ := os.ReadFile(file)
	last := -1
	for _, want := range texts {
		i := strings.Index(string(data), want)
		if i <= last {
			t.Errorf("log not appended in order: %q", want)
		}
		last = i
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if !strings.Contains(r.stderr.snapshot(), line) {
			t.Errorf("file diagnostic differs from stderr: %q", line)
		}
		stamp, _, ok := strings.Cut(line, " ")
		if !ok {
			t.Errorf("not timestamp+text: %q", line)
		}
		at, e := time.Parse(time.RFC3339Nano, stamp)
		if e != nil || at.Location() != time.UTC {
			t.Errorf("not RFC3339UTC: %q", line)
		}
	}
	status, why := callOpenCodeFixtureTool(r.peer, "chat.status", `{}`)
	if why != "" || !strings.Contains(status, "Recent problems:") {
		t.Fatalf("status lacks Recent problems: %q %q", status, why)
	}
	recent := status[strings.Index(status, "Recent problems:"):]
	last = -1
	for i := 11; i >= 2; i-- {
		n := strings.Index(recent, texts[i])
		if n <= last {
			t.Errorf("recent problems not newestfirst: %q", texts[i])
		}
		last = n
	}
	if strings.Contains(recent, texts[0]) || strings.Contains(recent, texts[1]) {
		t.Error("Recent problems exceeds last10")
	}
	// A refusal re-plans due, still-unseen mail; no quiet guarantee.
	next := r.land(5 * time.Second)
	if next.BatchID == lastRefused.BatchID {
		t.Errorf("refused batch identity reused: %s", next.BatchID)
	}
	for _, id := range ids[2:] { // Standard newest-ten plan; older two remain counted.
		if !strings.Contains(next.Prompt, id) {
			t.Errorf("re-planned batch missing still-unseen message %s: %q", id, next.Prompt)
		}
	}
	if !strings.Contains(next.Prompt, "2 earlier messages are waiting. Read them with the inbox tool.") {
		t.Errorf("re-planned batch lost older still-unseen messages: %q", next.Prompt)
	}
	for _, id := range ids {
		r.seen(id, false)
	}
}

// Capture stderr as well as the native bridge frames; the connector log must match
// the file byte for byte. This peer is the actual parent PID of the bridge.
func startOpenCodeOwnBridge(t *testing.T, h *runtimeHarness, path, subject, roomID string) (*openCodeBridge, *codexWakeTraceBuffer) {
	t.Helper()
	cmd := h.command(path, nil, "connector", "opencode", "bridge")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := &codexWakeTraceBuffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	b := &openCodeBridge{t: t, stdin: input, lines: make(chan string, 128), exited: make(chan struct{})}
	go func() {
		scanner := bufio.NewScanner(output)
		scanner.Buffer(make([]byte, 65536), 17<<20)
		for scanner.Scan() {
			b.lines <- scanner.Text()
		}
		close(b.lines)
	}()
	go func() { _ = cmd.Wait(); close(b.exited) }()
	t.Cleanup(func() {
		_ = input.Close()
		select {
		case <-b.exited:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-b.exited
		}
		if t.Failed() {
			t.Logf("connector stderr: %s", stderr.snapshot())
		}
	})
	root, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	hello, _ := json.Marshal(map[string]any{"version": 1, "kind": "hello", "payload": map[string]any{"session_id": subject, "project_root": root, "plugin_pid": os.Getpid(), "expected_room_id": roomID, "child_generation": 1}})
	b.write(string(hello))
	if ready := b.next(); !strings.Contains(ready, `"bridge.ready"`) {
		t.Fatalf("setup: ready=%s", ready)
	}
	return b, stderr
}

// The pin is member identity only. The older shared reader requires the
// removed authority_epoch; keep this tester fixture strict to the actual pin.
func openCodeFixtureResponse(b *openCodeBridge, method, payload string) copilotBridgeFrame {
	b.t.Helper()
	b.serial++
	id := fmt.Sprintf("fixture-call-%d", b.serial)
	b.write(fmt.Sprintf(`{"version":1,"kind":"request","id":%q,"method":%q,"payload":%s}`, id, method, payload))
	for {
		f := b.frame()
		if f.Kind == "event" && f.Method == "bridge.membership" {
			var p struct {
				Generation int            `json:"child_generation"`
				Fresh      bool           `json:"fresh_join"`
				Pin        map[string]any `json:"pinned_member"`
			}
			if json.Unmarshal(f.Payload, &p) != nil || p.Generation != 1 || len(p.Pin) != 1 || p.Pin["member_id"] == "" {
				b.t.Fatalf("setup: malformed identity-only membership: %s", f.Payload)
			}
			continue
		}
		if f.Kind == "response" && f.ID == id {
			return f
		}
		if f.Method == "mailbox.wake" || f.Method == "mail.land" {
			b.t.Fatalf("unexpected handover while waiting for %s: %s", method, f.Payload)
		}
	}
}
func callOpenCodeFixture(b *openCodeBridge, method, payload string) (map[string]any, string) {
	f := openCodeFixtureResponse(b, method, payload)
	if f.Error != nil {
		return nil, f.Error.Message
	}
	var value map[string]any
	if err := json.Unmarshal(f.Payload, &value); err != nil {
		b.t.Fatalf("setup: %s response %s", method, f.Payload)
	}
	return value, ""
}
func callOpenCodeFixtureTool(b *openCodeBridge, method, payload string) (string, string) {
	f := openCodeFixtureResponse(b, method, payload)
	if f.Error != nil {
		return "", f.Error.Message
	}
	var text string
	if err := json.Unmarshal(f.Payload, &text); err != nil {
		b.t.Fatalf("%s not rendered text: %s", method, f.Payload)
	}
	return text, ""
}
