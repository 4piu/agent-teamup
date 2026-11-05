//go:build acceptance && p6one

package followup

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// CLAUDESTOP (AT-289, implementation/2026-11-05-claudestop-stop-current-task-
// for-claude-contract-claude.md §Acceptance A-1 to A-6; A-7 is the developer's
// unit test): Stop current task for a managed Claude worker. A-1 to A-5 run the
// real core and the real session-manager host with `claude` replaced by
// fake-claude, which answers the interrupt request with the F-STOP frames
// (control success with still_queued, the stopped turn's result
// error_during_execution and a cancelled command_lifecycle, queued frames start
// next). Markers in a mail steer the fake turn: (LONG) stays open until
// interrupted, (BUSY<n>) for n seconds, (TOOLS) ends a stopped turn
// aborted_tools. records/interrupt-mode sets the answer: success, error:<text>
// or silent. A-6 runs the owner's signed-in Claude Code (haiku).
//
// Run: go test -tags 'acceptance p6one' -count=1 -timeout 30m -v -run '^TestClaudestop' ./acceptance/followup

const (
	csDidntStop    = "Claude Code didn't stop the task: "
	csDidntConfirm = "Claude Code didn't confirm that the task stopped."
)

type csRoom struct {
	*p6RealHost
	channel string
}

func newCsRoom(t *testing.T) *csRoom {
	t.Helper()
	return &csRoom{p6RealHost: newP6RealHost(t)}
}

// worker is a running and idle managed worker with mail delivered quickly.
func (r *csRoom) worker(name string) string {
	r.f.t.Helper()
	c := r.llStart(name)
	r.channel = r.f.channelID(r.owner)
	return c.MemberID
}

func (r *csRoom) mail(member, text string) string {
	r.f.t.Helper()
	return r.f.post(r.f.sender(), r.channel, member, text, nil).ID
}

func (r *csRoom) busy(member string) bool {
	w := r.llWorker(member)
	return w.State == "running" && w.SubState != nil && *w.SubState == "busy"
}

func (r *csRoom) waitBusy(member string) {
	r.f.t.Helper()
	r.f.waitFor(60*time.Second, func() bool { return r.busy(member) }, "the worker running and busy")
}

func (r *csRoom) waitIdle(member string, within time.Duration) {
	r.f.t.Helper()
	r.f.waitFor(within, func() bool { return r.llWorker(member).idle() }, "the worker running and idle")
}

// stop sends Stop current task and returns the HTTP status and, when admitted,
// the command once it ends.
func (r *csRoom) stop(member string) (int, p6Command) {
	r.f.t.Helper()
	res := r.f.do(http.MethodPost, "/v1/workers/"+member+"/commands", r.owner, map[string]any{"kind": "stop_task", "idempotency_key": "cs-stop-" + randomHex32()[:8], "args": map[string]any{}})
	if res.Status != http.StatusCreated {
		return res.Status, p6Command{}
	}
	var c p6Command
	res.decode(r.f.t, &c)
	if c.State == "pending" {
		c = r.waitCommand(member, c.CommandID, 40*time.Second)
	}
	return res.Status, c
}

func (r *csRoom) interrupts() []string {
	files, _ := filepath.Glob(filepath.Join(r.records, "interrupt-*.json"))
	return files
}

func (r *csRoom) frames(glob string) []string {
	files, _ := filepath.Glob(filepath.Join(r.records, glob))
	return files
}

func (r *csRoom) setInterruptMode(mode string) {
	r.f.t.Helper()
	if err := os.WriteFile(filepath.Join(r.records, "interrupt-mode"), []byte(mode), 0o600); err != nil {
		r.f.t.Fatal(err)
	}
}

// watchStates records every state/sub_state the worker shows until stopped.
func (r *csRoom) watchStates(member string) (stop func() []string) {
	var mu sync.Mutex
	var seen []string
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for {
			if st, sub, ok := (&ihRoom{r.p6RealHost}).stateQuietly(member); ok {
				key := st + "/" + sub
				mu.Lock()
				if len(seen) == 0 || seen[len(seen)-1] != key {
					seen = append(seen, key)
				}
				mu.Unlock()
			}
			select {
			case <-done:
				return
			case <-time.After(150 * time.Millisecond):
			}
		}
	}()
	return func() []string {
		close(done)
		<-finished
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func csNeverRecovers(t *testing.T, states []string) {
	t.Helper()
	for _, s := range states {
		if strings.HasPrefix(s, "recovering") || strings.HasPrefix(s, "needs_you") || strings.HasPrefix(s, "error") {
			t.Errorf("CLAUDESTOP_PRODUCT_FAILURE: the worker showed %q after the stop; states in order: %v", s, states)
		}
	}
}

func (r *csRoom) waitSeenBy(messageID, member string, within time.Duration) {
	r.f.t.Helper()
	r.f.waitFor(within, func() bool {
		res := r.f.do(http.MethodGet, "/v1/messages/"+messageID, r.owner, nil)
		var doc struct {
			ReadState []struct {
				MemberID string  `json:"member_id"`
				SeenAt   *string `json:"seen_at"`
			} `json:"read_state"`
			Message struct {
				ReadState []struct {
					MemberID string  `json:"member_id"`
					SeenAt   *string `json:"seen_at"`
				} `json:"read_state"`
			} `json:"message"`
		}
		if res.Status != http.StatusOK || json.Unmarshal(res.Body, &doc) != nil {
			return false
		}
		states := doc.ReadState
		if len(states) == 0 {
			states = doc.Message.ReadState
		}
		for _, s := range states {
			if s.MemberID == member && s.SeenAt != nil {
				return true
			}
		}
		return false
	}, "the worker's read state for message "+messageID+" becomes Seen")
}

// stopAndCheck is A-1 and A-2: the worker is busy in a stoppable turn; a stop on
// an idle worker is refused and on a busy one is admitted and ends done; the
// worker goes idle without recovering; the next mail lands, is taken and Seen.
func (r *csRoom) stopAndCheck(t *testing.T, name, marker string) {
	t.Helper()
	m := r.worker(name)
	// Stop current task is accepted only while the worker is running and busy
	// (host.md section 16): on an idle worker it is refused, at admission or by the host.
	if status, cmd := r.stop(m); status != http.StatusConflict && (status != http.StatusCreated || cmd.State == "done") {
		t.Errorf("Stop current task on an idle worker answered %d, command %q; want a refusal", status, cmd.State)
	}
	if n := len(r.interrupts()); n != 0 {
		t.Fatalf("CLAUDESTOP_PRODUCT_FAILURE: a stop on an idle worker sent %d interrupt requests to the app, want none", n)
	}
	stopWatch := r.watchStates(m)
	r.mail(m, name+" "+marker+" a turn that stays open")
	r.waitBusy(m)
	status, cmd := r.stop(m)
	if status != http.StatusCreated || cmd.State != "done" {
		text := ""
		if cmd.ResultText != nil {
			text = *cmd.ResultText
		}
		t.Fatalf("CLAUDESTOP_PRODUCT_FAILURE: Stop current task on a busy worker: status %d, command %q %q, want 201 and done", status, cmd.State, text)
	}
	r.waitIdle(m, 15*time.Second)
	next := r.mail(m, name+" the next message")
	r.f.waitFor(40*time.Second, func() bool { return len(r.frames("user-*.json")) >= 2 }, "the next mail is landed and taken by the app")
	r.waitSeenBy(next, m, 30*time.Second)
	r.waitIdle(m, 15*time.Second)
	csNeverRecovers(t, stopWatch())
	if n := len(r.interrupts()); n != 1 {
		t.Errorf("the app received %d interrupt requests, want 1", n)
	}
	if n := len(r.launches()); n != 1 {
		t.Errorf("the app was launched %d times, want once (a stop restarts nothing)", n)
	}
}

// A-1 (C-1, C-2, C-3; seam page-room-host-app): a busy worker is stopped while
// answering. Stop current task is refused while idle and ends done while busy.
func TestClaudestopA1StopWhileAnswering(t *testing.T) {
	newCsRoom(t).stopAndCheck(t, "cs-a1", "(LONG)")
}

// A-2 (C-3; regression): the same, the stop ending aborted_tools.
func TestClaudestopA2StopDuringATool(t *testing.T) {
	r := newCsRoom(t)
	r.stopAndCheck(t, "cs-a2", "(LONG)(TOOLS)")
	if got := r.frames("turn-cancelled-*.json"); len(got) != 1 {
		t.Fatalf("CLAUDESTOP_SETUP_FAILURE: the fake app cancelled %d turns, want 1", len(got))
	} else if raw, _ := os.ReadFile(got[0]); !strings.Contains(string(raw), `"aborted_tools"`) {
		t.Errorf("CLAUDESTOP_SETUP_FAILURE: the fake turn did not end aborted_tools: %s", raw)
	}
}

// A-3 (C-2; failure): the app answers the interrupt with an error, and, in a
// separate run, does not answer. The command fails with each text exactly, the
// worker stays running and busy until the app's own result, and nothing restarts.
func TestClaudestopA3AppAnswersErrorOrNothing(t *testing.T) {
	for _, c := range []struct {
		name, mode, text string
		within           time.Duration
	}{
		{"error", "error:Nothing is running", csDidntStop + "Nothing is running.", 20 * time.Second},
		{"silent", "silent", csDidntConfirm, 25 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newCsRoom(t)
			m := r.worker("cs-a3-" + c.name)
			r.setInterruptMode(c.mode)
			r.mail(m, "cs-a3 (BUSY40) a turn that ends by itself")
			r.waitBusy(m)
			began := time.Now()
			status, cmd := r.stop(m)
			took := time.Since(began)
			text := ""
			if cmd.ResultText != nil {
				text = *cmd.ResultText
			}
			if status != http.StatusCreated || cmd.State != "failed" || text != c.text {
				t.Fatalf("CLAUDESTOP_PRODUCT_FAILURE: stop with the app answering %q: status %d, command %q %q, want failed %q", c.mode, status, cmd.State, text, c.text)
			}
			if took > c.within {
				t.Errorf("the failure took %s, want within %s", took, c.within)
			}
			if !r.busy(m) {
				t.Errorf("the worker is not running and busy right after the failed stop: %+v", r.llWorker(m))
			}
			r.f.waitFor(60*time.Second, func() bool { return len(r.frames("turn-done-*.json")) == 1 }, "the app's own turn ends")
			r.waitIdle(m, 15*time.Second)
			if n := len(r.launches()); n != 1 {
				t.Errorf("the app was launched %d times, want once", n)
			}
		})
	}
}

// A-4 (C-4; failure): a second landing is queued in the app when Stop is sent.
// In the fake the landing waits behind a turn the app runs on its own (as Claude
// Code does after a background task ends; the host lands nothing while its
// worker is busy, so this is how a landing comes to be queued behind a turn).
// The interrupt names the landing in still_queued, the worker stays running and
// busy after the stopped turn's result until the landing's own turn ends, the
// landing is taken once and runs, and nothing is landed twice.
func TestClaudestopA4QueuedLandingCarriesOn(t *testing.T) {
	r := newCsRoom(t)
	m := r.worker("cs-a4")
	landing := r.mail(m, "cs-a4 (QUEUED)(BUSY8) the landing behind the app's own turn")
	r.f.waitFor(60*time.Second, func() bool { return len(r.frames("user-*.json")) >= 1 }, "the landing reaches the app")
	r.waitBusy(m)
	status, cmd := r.stop(m)
	if status != http.StatusCreated || cmd.State != "done" {
		t.Fatalf("CLAUDESTOP_PRODUCT_FAILURE: stop with a landing queued: status %d, command %q", status, cmd.State)
	}
	if got := r.interrupts(); len(got) != 1 {
		t.Fatalf("the app received %d interrupt requests, want 1", len(got))
	} else if raw, _ := os.ReadFile(got[0]); !regexp.MustCompile(`"still_queued":\["[0-9a-f-]{36}"\]`).Match(raw) {
		t.Fatalf("CLAUDESTOP_SETUP_FAILURE: the interrupt did not find the landing queued: %s", raw)
	}
	// The stopped turn's result must not make the worker idle while the landing is queued.
	time.Sleep(2 * time.Second)
	if !r.busy(m) {
		t.Errorf("CLAUDESTOP_PRODUCT_FAILURE: with a landing still queued the worker is %+v, want running busy", r.llWorker(m))
	}
	r.f.waitFor(40*time.Second, func() bool { return len(r.frames("turn-done-*.json")) == 1 }, "the queued landing's turn runs to its end")
	r.waitIdle(m, 15*time.Second)
	r.waitSeenBy(landing, m, 30*time.Second)
	time.Sleep(3 * time.Second)
	if n := len(r.frames("user-*.json")); n != 1 {
		t.Errorf("CLAUDESTOP_PRODUCT_FAILURE: %d landings reached the app, want 1 (nothing landed again)", n)
	}
	if n := len(r.launches()); n != 1 {
		t.Errorf("the app was launched %d times, want once", n)
	}
}

// A-5 (C-1; regression): the capability report offers stop_task for the Claude
// adapter, and protocol/p6-3.yaml says the same.
func TestClaudestopA5CapabilityReport(t *testing.T) {
	r := newCsRoom(t)
	var hosts struct {
		Hosts []struct {
			Report struct {
				Adapters []struct {
					Adapter      string `json:"adapter"`
					Capabilities struct {
						StopTask *bool `json:"stop_task"`
					} `json:"capabilities"`
				} `json:"adapters"`
			} `json:"report"`
		} `json:"hosts"`
	}
	r.f.do(http.MethodGet, "/v1/hosts", r.owner, nil).decode(t, &hosts)
	found := false
	for _, h := range hosts.Hosts {
		for _, a := range h.Report.Adapters {
			if a.Adapter == "claude-stream-json" {
				found = true
				if a.Capabilities.StopTask == nil || !*a.Capabilities.StopTask {
					t.Errorf("CLAUDESTOP_PRODUCT_FAILURE: the report says claude-stream-json stop_task is %s, want true", csBool(a.Capabilities.StopTask))
				}
			}
		}
	}
	if !found {
		t.Fatalf("CLAUDESTOP_SETUP_FAILURE: the report lists no claude-stream-json adapter")
	}
	raw, err := os.ReadFile(filepath.Join(r.f.repoRoot(), "protocol", "p6-3.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`claude-stream-json: \{capabilities: \{compact: false, stop_task: true,`).Match(raw) {
		t.Errorf("CLAUDESTOP_PRODUCT_FAILURE: protocol/p6-3.yaml does not pin claude-stream-json stop_task: true")
	}
}

func csBool(b *bool) string {
	if b == nil {
		return "absent"
	}
	return map[bool]string{true: "true", false: "false"}[*b]
}

// Fixture self-check (no product, no room): the fake app answers the interrupt
// with the frames the F-STOP record shows (packet 2026-11-05, Claude Code
// 2.1.302): control success with still_queued, then the stopped turn's result
// error_during_execution with the landed frame's UUID and a cancelled
// command_lifecycle, then the queued frame's own turn; an error answer or no
// answer stops nothing.
func TestClaudestopFixtureSelfCheck(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(f.root, "fakeclaude")
	bin := filepath.Join(dir, "claude")
	f.goBuildTagged(".", bin, "./acceptance/followup/fake-claude", "acceptance")
	run := func(mode string, frames []string, wait time.Duration) []map[string]any {
		_ = os.MkdirAll(filepath.Join(dir, "records"), 0o700)
		if mode != "" {
			_ = os.WriteFile(filepath.Join(dir, "records", "interrupt-mode"), []byte(mode), 0o600)
		}
		cmd := exec.Command(bin, "--session-id", "00000000-0000-4000-8000-000000000001")
		cmd.Dir = f.root
		stdin, _ := cmd.StdinPipe()
		stdout, _ := cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var out []map[string]any
		done := make(chan struct{})
		go func() {
			defer close(done)
			dec := json.NewDecoder(stdout)
			for {
				var v map[string]any
				if dec.Decode(&v) != nil {
					return
				}
				mu.Lock()
				out = append(out, v)
				mu.Unlock()
			}
		}()
		for _, fr := range frames {
			_, _ = stdin.Write([]byte(fr + "\n"))
			time.Sleep(300 * time.Millisecond)
		}
		time.Sleep(wait)
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		<-done
		_ = os.RemoveAll(filepath.Join(dir, "records"))
		mu.Lock()
		defer mu.Unlock()
		return out
	}
	user := func(uuid, text string) string {
		raw, _ := json.Marshal(map[string]any{"type": "user", "uuid": uuid, "message": map[string]any{"role": "user", "content": text}})
		return string(raw)
	}
	interrupt := `{"type":"control_request","request_id":"r1","request":{"subtype":"interrupt"}}`
	kinds := func(frames []map[string]any) []string {
		var k []string
		for _, fr := range frames {
			key, _ := fr["type"].(string)
			if key == "system" {
				continue
			}
			if st, ok := fr["state"].(string); ok {
				key += ":" + st
			}
			if st, ok := fr["subtype"].(string); ok {
				key += ":" + st
			}
			if tr, ok := fr["terminal_reason"].(string); ok {
				key += ":" + tr
			}
			if r, ok := fr["response"].(map[string]any); ok {
				if st, ok := r["subtype"].(string); ok {
					key += ":" + st
				}
			}
			k = append(k, key)
		}
		return k
	}
	index := func(got []string, want string) int {
		for i, k := range got {
			if k == want {
				return i
			}
		}
		return -1
	}
	// A stopped turn with one frame queued behind the held one.
	got := kinds(run("", []string{user("u-1", "(LONG)"), interrupt}, 500*time.Millisecond))
	want := []string{"command_lifecycle:started", "control_response:success", "result:error_during_execution:aborted_streaming", "command_lifecycle:cancelled", "assistant"}
	if len(got) < 4 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] || got[3] != want[3] {
		t.Errorf("stopped turn frames: %v, want %v first", got, want[:4])
	}
	// The stopped turn ends aborted_tools with (TOOLS).
	if got := kinds(run("", []string{user("u-1", "(LONG)(TOOLS)"), interrupt}, 300*time.Millisecond)); index(got, "result:error_during_execution:aborted_tools") < 0 {
		t.Errorf("(TOOLS) turn frames: %v", got)
	}
	// A frame behind the app's own turn stays queued; the interrupt names it and it runs next.
	got = kinds(run("", []string{user("u-1", "(QUEUED)(BUSY1)"), interrupt}, 2500*time.Millisecond))
	if i, j, k := index(got, "result:error_during_execution:aborted_streaming"), index(got, "command_lifecycle:started"), index(got, "result:success"); i < 0 || j < i || k < j {
		t.Errorf("queued frame frames: %v, want the app's own stopped turn, then the frame started, then its result", got)
	}
	// An error answer and silence stop nothing.
	if got := kinds(run("error:Nothing is running", []string{user("u-1", "(BUSY1)"), interrupt}, 1500*time.Millisecond)); index(got, "control_response:error") < 0 || index(got, "result:success") < 0 || index(got, "result:error_during_execution:aborted_streaming") >= 0 {
		t.Errorf("error answer frames: %v", got)
	}
	if got := kinds(run("silent", []string{user("u-1", "(BUSY1)"), interrupt}, 1500*time.Millisecond)); index(got, "control_response:success") >= 0 || index(got, "control_response:error") >= 0 || index(got, "result:success") < 0 {
		t.Errorf("silent frames: %v", got)
	}
	// An idle interrupt is answered success and changes nothing.
	if got := kinds(run("", []string{interrupt}, 200*time.Millisecond)); len(got) != 1 || got[0] != "control_response:success" {
		t.Errorf("idle interrupt frames: %v", got)
	}
}

// A-6 (C-2, C-3; real app, harness integration change): the owner's signed-in
// Claude Code on the cheapest model (haiku), a scratch room. A worker writing a
// long answer is stopped; the command ends done, the worker is idle without
// recovering, and the next message is answered (Seen, and the turn ends).
func TestClaudestopA6RealClaude(t *testing.T) {
	claude, err := exec.LookPath("claude")
	if err != nil {
		t.Fatalf("fixture precondition: the owner's installed claude: %v", err)
	}
	f := newFixture(t)
	// The fixture gives empty HOME/XDG roots; Claude must see the owner's signed-in
	// install (AGENTS section 7), and not the parent room's connector variables.
	var env []string
	for _, kv := range f.env {
		if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "XDG_") {
			continue
		}
		env = append(env, kv)
	}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "XDG_") {
			env = append(env, kv)
		}
	}
	f.env = env
	f.installSessionManager()
	section, _ := json.Marshal(map[string]any{"claude_binary": claude})
	f.writeCfg("plugins/"+sessionManagerID+".json", string(section))
	tpl, _ := json.Marshal(map[string]any{"claude-worker": map[string]any{"adapter": "claude-stream-json", "model": "haiku"}})
	f.writeCfg("templates.json", string(tpl))
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	h := &p6RealHost{f: f, owner: f.operator()}
	var hosts struct {
		Hosts []struct {
			HostID string          `json:"host_id"`
			Report json.RawMessage `json:"report"`
		} `json:"hosts"`
	}
	f.waitFor(60*time.Second, func() bool {
		res := f.do(http.MethodGet, "/v1/hosts", h.owner, nil)
		return res.Status == http.StatusOK && json.Unmarshal(res.Body, &hosts) == nil && len(hosts.Hosts) == 1 && string(hosts.Hosts[0].Report) != "null"
	}, "the session-manager host listed with its capability report")
	h.hostID = hosts.Hosts[0].HostID
	// Only conversations this run creates are removed: every folder of the run is under its unique root.
	t.Cleanup(func() {
		home, _ := os.UserHomeDir()
		slug := regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(f.root, "-")
		dirs, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", slug+"*"))
		for _, dir := range dirs {
			_ = os.RemoveAll(dir)
		}
	})
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "0", "fetch_interval_ms", "2000"))
	if out, code := f.reload(); code != 0 {
		t.Fatalf("fixture precondition: reload settings.json: %d\n%s", code, out)
	}
	r := &csRoom{p6RealHost: h}
	// The cheapest model the owner's Claude lists, with an effort level when it offers any.
	var rep struct {
		Hosts []struct {
			Report struct {
				Adapters []struct {
					Adapter string `json:"adapter"`
					Models  []struct {
						Model   string   `json:"model"`
						Efforts []string `json:"efforts"`
					} `json:"models"`
				} `json:"adapters"`
			} `json:"report"`
		} `json:"hosts"`
	}
	f.do(http.MethodGet, "/v1/hosts", h.owner, nil).decode(t, &rep)
	var effort any
	for _, host := range rep.Hosts {
		for _, a := range host.Report.Adapters {
			for _, mdl := range a.Models {
				if a.Adapter == "claude-stream-json" && mdl.Model == "haiku" && len(mdl.Efforts) > 0 {
					effort = mdl.Efforts[0]
					for _, e := range mdl.Efforts {
						if e == "low" {
							effort = e
						}
					}
				}
			}
		}
	}
	t.Logf("fixture chooses model haiku, effort %v", effort)
	c := h.create("cs-a6", "haiku", effort)
	if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 120*time.Second); cmd.State != "done" {
		text := ""
		if cmd.ResultText != nil {
			text = *cmd.ResultText
		}
		t.Fatalf("fixture precondition: the create ends done: state %q, text %q", cmd.State, text)
	}
	m := c.MemberID
	r.channel = f.channelID(h.owner)
	r.waitIdle(m, 120*time.Second)
	stopWatch := r.watchStates(m)
	r.mail(m, "(CSTOP-LONG) Write the integers from 1 to 500, one per line, with a sentence about each, then end your turn.")
	r.waitBusy(m)
	time.Sleep(3 * time.Second) // Claude is generating
	status, cmd := r.stop(m)
	if status != http.StatusCreated || cmd.State != "done" {
		text := ""
		if cmd.ResultText != nil {
			text = *cmd.ResultText
		}
		t.Fatalf("CLAUDESTOP_PRODUCT_FAILURE: Stop current task on real Claude Code: status %d, command %q %q", status, cmd.State, text)
	}
	r.waitIdle(m, 30*time.Second)
	next := r.mail(m, "(CSTOP-NEXT) Do nothing and end your turn.")
	r.waitSeenBy(next, m, 120*time.Second)
	r.waitIdle(m, 120*time.Second)
	csNeverRecovers(t, stopWatch())
}
