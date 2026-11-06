//go:build acceptance && p6one

package followup

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"testing"
	"time"
)

// NEXTMODEL (AT-202, implementation/2026-11-06-nextmodel-busy-model-change-next-
// turn-contract-claude.md §Acceptance A-2 to A-6; A-1 is Tess's page journey, A-7
// and A-8 the developers' unit tests). The real core and the real session-manager
// host with `claude` replaced by fake-claude, which holds a turn on request and
// reports the model each turn runs on. Markers in a mail steer the fake turn:
// (HOLD) stays open until records/release-<member> appears (or an interrupt),
// (NATIVEAFTER) makes the app start a turn of its own the moment the turn ends,
// held until records/release-native. records/turn-<start|end>-<member>-<ns>.json
// note the model each turn ran on; records/set-model-<ns>.json note each switch
// the host wrote; records/set-model-mode "ignore" makes the app answer a switch
// with success and keep its model.
//
// The pairs: the worker starts on sonnet/medium; B is haiku (no effort); C is
// sonnet/high.
//
// Run: go test -tags 'acceptance p6one' -count=1 -timeout 30m -v -run '^TestNextmodel' ./acceptance/followup

const (
	nmReplaced    = "Replaced by a later model change."
	nmUnconfirmed = "The app didn't confirm the change."
	nmStopped     = "The model wasn't changed because the worker stopped before its turn ended."
)

type nmTurn struct {
	Phase string `json:"phase"`
	UUID  string `json:"uuid"`
	Model string `json:"model"`
	AtMs  int64  `json:"at_ms"`
}

type nmSwitch struct {
	AtMs     int64  `json:"at_ms"`
	Model    string `json:"model"`
	TurnOpen bool   `json:"turn_open"`
}

type nmRoom struct {
	*csRoom
	member string
}

func newNmRoom(t *testing.T) *nmRoom {
	t.Helper()
	r := &nmRoom{csRoom: newCsRoom(t)}
	r.member = r.worker("nm-worker")
	return r
}

// turns are the start and end notes of the turns the app ran, oldest first.
func (r *nmRoom) turns() []nmTurn {
	var out []nmTurn
	for _, phase := range []string{"start", "end"} {
		files, _ := filepath.Glob(filepath.Join(r.records, "turn-"+phase+"-"+r.member+"-*.json"))
		for _, file := range files {
			var tr nmTurn
			if raw, err := os.ReadFile(file); err == nil && json.Unmarshal(raw, &tr) == nil {
				out = append(out, tr)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AtMs < out[j].AtMs })
	return out
}

func (r *nmRoom) turnsOf(phase string) []nmTurn {
	var out []nmTurn
	for _, tr := range r.turns() {
		if tr.Phase == phase {
			out = append(out, tr)
		}
	}
	return out
}

// switches are the model switches the host wrote to the app, oldest first.
func (r *nmRoom) switches() []nmSwitch {
	files, _ := filepath.Glob(filepath.Join(r.records, "set-model-[0-9]*.json"))
	sort.Strings(files)
	var out []nmSwitch
	for _, file := range files {
		var s nmSwitch
		if raw, err := os.ReadFile(file); err == nil && json.Unmarshal(raw, &s) == nil {
			out = append(out, s)
		}
	}
	return out
}

func (r *nmRoom) release(name string) {
	r.f.t.Helper()
	if err := os.WriteFile(filepath.Join(r.records, name), nil, 0o600); err != nil {
		r.f.t.Fatal(err)
	}
}

// hold mails a held turn and waits until the app has begun it and the worker is busy.
func (r *nmRoom) hold(marker string) {
	r.f.t.Helper()
	before := len(r.turnsOf("start"))
	r.mail(r.member, "nextmodel hold "+marker)
	r.f.waitFor(60*time.Second, func() bool { return len(r.turnsOf("start")) > before }, "the held turn begun by the app")
	r.waitBusy(r.member)
}

// change sends change_model and returns the command without waiting. A refusal
// (the base's answer for a busy worker) fails the case.
func (r *nmRoom) change(model string, effort any) p6Command {
	r.f.t.Helper()
	res := r.f.do(http.MethodPost, "/v1/workers/"+r.member+"/commands", r.owner, map[string]any{"kind": "change_model", "args": map[string]any{"model": model, "effort": effort}, "idempotency_key": "nm-cm-" + randomHex32()[:10]})
	if res.Status != http.StatusCreated {
		r.f.t.Fatalf("NEXTMODEL_PRODUCT_FAILURE: change_model on a busy worker is admitted (201), got %d %s", res.Status, res.Body)
	}
	var c p6Command
	res.decode(r.f.t, &c)
	return c
}

func (r *nmRoom) command(id string) p6Command {
	var c p6Command
	r.f.do(http.MethodGet, "/v1/workers/"+r.member+"/commands/"+id, r.owner, nil).decode(r.f.t, &c)
	return c
}

func (c p6Command) result() string {
	if c.ResultText == nil {
		return ""
	}
	return *c.ResultText
}

// settled waits for a command to leave pending.
func (r *nmRoom) settled(c p6Command, within time.Duration) p6Command {
	r.f.t.Helper()
	return r.waitCommand(r.member, c.CommandID, within)
}

// stays checks that a command is still pending and the worker busy for the next
// few seconds, with no switch written.
func (r *nmRoom) stays(t *testing.T, c p6Command, what string) {
	t.Helper()
	for i := 0; i < 6; i++ {
		time.Sleep(500 * time.Millisecond)
		if got := r.command(c.CommandID); got.State != "pending" {
			t.Fatalf("NEXTMODEL_PRODUCT_FAILURE: %s: the change stays pending while the turn is open, got %+v", what, got)
		}
	}
	if !r.busy(r.member) {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: %s: the worker stays running and busy", what)
	}
	if n := len(r.switches()); n != 0 {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: %s: nothing is sent to the app while the turn is open, got %d switches", what, n)
	}
}

func (r *nmRoom) pair() (string, string) {
	w := r.p6RealHost.worker(r.member)
	var model, effort string
	if w != nil && w.Model != nil {
		model = *w.Model
	}
	if w != nil && w.Effort != nil {
		effort = *w.Effort
	}
	return model, effort
}

func (r *nmRoom) wantPair(t *testing.T, model, effort, when string) {
	t.Helper()
	if m, e := r.pair(); m != model || e != effort {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: %s: the worker's pair is %s/%q, got %s/%q", when, model, effort, m, e)
	}
}

// nextTurnModel mails one message and returns the model its turn ran on.
func (r *nmRoom) nextTurnModel(t *testing.T) string {
	t.Helper()
	before := len(r.turnsOf("start"))
	r.mail(r.member, "nextmodel plain")
	r.f.waitFor(60*time.Second, func() bool { return len(r.turnsOf("start")) > before }, "the next message's turn begun")
	r.waitIdle(r.member, 60*time.Second)
	return r.turnsOf("start")[before].Model
}

func (r *nmRoom) frameCount() int { return len(r.arFrames(r.member)) }

// A-2 (M-4, M-2; failure): stop_task while a change waits ends done without waiting
// for the change; the stopped turn's end applies the change.
func TestNextmodelA2StopTaskWhileChangeWaits(t *testing.T) {
	r := newNmRoom(t)
	r.hold("(HOLD)")
	frames := r.frameCount()
	c := r.change("haiku", nil)
	r.stays(t, c, "A-2")
	started := time.Now()
	status, stop := r.stop(r.member)
	if status != http.StatusCreated || stop.State != "done" {
		t.Fatalf("NEXTMODEL_PRODUCT_FAILURE: stop_task while a change waits ends done, got %d %+v", status, stop)
	}
	if took := time.Since(started); took > 20*time.Second {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: stop_task does not wait for the change: took %v", took)
	}
	if got := r.settled(c, 40*time.Second); got.State != "done" {
		t.Fatalf("NEXTMODEL_PRODUCT_FAILURE: the stopped turn's end applies the change: %+v", got)
	}
	r.waitIdle(r.member, 40*time.Second)
	r.wantPair(t, "haiku", "", "A-2 after the change applied")
	sw, ends := r.switches(), r.turnsOf("end")
	if len(sw) != 1 || sw[0].Model != "haiku" || len(ends) == 0 || sw[0].AtMs < ends[0].AtMs {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: one switch to haiku, written after the stopped turn ended: switches %+v ends %+v", sw, ends)
	}
	if ends[0].Model != "sonnet" {
		t.Errorf("the stopped turn ran on its starting model, got %q", ends[0].Model)
	}
	if n := r.frameCount(); n != frames {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: the change woke the worker: %d frames landed, want %d", n, frames)
	}
	if m := r.nextTurnModel(t); m != "haiku" {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: the next message's turn runs on the new model: got %q", m)
	}
}

// A-3 (M-5; failure): a second change replaces the first; a change back to the
// current pair leaves nothing waiting.
func TestNextmodelA3LatestChangeWins(t *testing.T) {
	r := newNmRoom(t)
	r.hold("(HOLD)")
	first := r.change("haiku", nil)
	second := r.change("sonnet", "high")
	if got := r.settled(first, 30*time.Second); got.State != "failed" || got.result() != nmReplaced {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: the first change ends failed with %q, got %+v", nmReplaced, got)
	}
	r.stays(t, second, "A-3 second change")
	r.release("release-" + r.member)
	if got := r.settled(second, 40*time.Second); got.State != "done" {
		t.Fatalf("NEXTMODEL_PRODUCT_FAILURE: the second change applies at the turn's end: %+v", got)
	}
	r.waitIdle(r.member, 40*time.Second)
	r.wantPair(t, "sonnet", "high", "A-3 after the second change")
	if sw := r.switches(); len(sw) != 1 || sw[0].Model != "sonnet" {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: only the second change is written: %+v", sw)
	}
}

func TestNextmodelA3ChangeBackToCurrentPair(t *testing.T) {
	r := newNmRoom(t)
	r.hold("(HOLD)")
	first := r.change("haiku", nil)
	back := r.change("sonnet", "medium")
	if back.State != "done" {
		back = r.settled(back, 10*time.Second)
	}
	if back.State != "done" {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: a change back to the current pair is done at once, got %+v", back)
	}
	if got := r.settled(first, 10*time.Second); got.State != "failed" || got.result() != nmReplaced {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: the earlier change ends failed with %q, got %+v", nmReplaced, got)
	}
	r.release("release-" + r.member)
	r.waitIdle(r.member, 40*time.Second)
	r.wantPair(t, "sonnet", "medium", "A-3 after the change back")
	if sw := r.switches(); len(sw) != 0 {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: nothing applies at the turn's end: %+v", sw)
	}
	if m := r.nextTurnModel(t); m != "sonnet" {
		t.Errorf("the next turn runs on the unchanged model, got %q", m)
	}
}

// A-4 (M-6; failure): stop, and the app exiting, while a change waits.
func TestNextmodelA4StopWhileChangeWaits(t *testing.T) {
	r := newNmRoom(t)
	r.hold("(HOLD)")
	c := r.change("haiku", nil)
	r.stays(t, c, "A-4 stop")
	started := time.Now()
	res := r.f.do(http.MethodPost, "/v1/workers/"+r.member+"/commands", r.owner, map[string]any{"kind": "stop", "args": map[string]any{}, "idempotency_key": "nm-stop-" + randomHex32()[:8]})
	if res.Status != http.StatusCreated {
		t.Fatalf("stop = %d %s", res.Status, res.Body)
	}
	var stop p6Command
	res.decode(t, &stop)
	if got := r.settled(stop, 60*time.Second); got.State != "done" {
		t.Errorf("stop ends done: %+v", got)
	}
	if took := time.Since(started); took > 40*time.Second {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: stop did not wait for the change: took %v", took)
	}
	if got := r.settled(c, 30*time.Second); got.State != "failed" || got.result() != nmStopped {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: the change ends failed with %q, got %+v", nmStopped, got)
	}
	r.wantPair(t, "sonnet", "medium", "A-4 after stop")
	if sw := r.switches(); len(sw) != 0 {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: nothing was written to the app: %+v", sw)
	}
}

func TestNextmodelA4AppExitsWhileChangeWaits(t *testing.T) {
	r := newNmRoom(t)
	r.hold("(HOLD)")
	c := r.change("haiku", nil)
	r.stays(t, c, "A-4 app exit")
	launches := r.launches()
	if len(launches) == 0 {
		t.Fatalf("fixture precondition: a managed launch")
	}
	pid := launches[len(launches)-1].PID
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill the fake app %d: %v", pid, err)
	}
	if got := r.settled(c, 60*time.Second); got.State != "failed" || got.result() != nmStopped {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: the change ends failed with %q, got %+v", nmStopped, got)
	}
	r.wantPair(t, "sonnet", "medium", "A-4 after the app exit")
	if sw := r.switches(); len(sw) != 0 {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: nothing was written to the app: %+v", sw)
	}
}

// A-5 (M-2; failure): the app answers the switch with success but keeps its model.
func TestNextmodelA5AppRefusesTheSwitch(t *testing.T) {
	r := newNmRoom(t)
	if err := os.WriteFile(filepath.Join(r.records, "set-model-mode"), []byte("ignore"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.hold("(HOLD)")
	c := r.change("haiku", nil)
	r.stays(t, c, "A-5")
	r.release("release-" + r.member)
	if got := r.settled(c, 60*time.Second); got.State != "failed" || got.result() != nmUnconfirmed {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: the change ends failed with %q, got %+v", nmUnconfirmed, got)
	}
	r.waitIdle(r.member, 60*time.Second)
	r.wantPair(t, "sonnet", "medium", "A-5 after the refusal")
	if m := r.nextTurnModel(t); m != "sonnet" {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: the next message runs on the old pair, got %q", m)
	}
}

// A-6 (M-3; failure): the app starts a turn of its own as the held turn ends; the
// change applies at the end of that turn.
func TestNextmodelA6AppStartedTurn(t *testing.T) {
	r := newNmRoom(t)
	r.hold("(HOLD)(NATIVEAFTER)")
	c := r.change("haiku", nil)
	r.release("release-" + r.member)
	r.f.waitFor(40*time.Second, func() bool {
		for _, tr := range r.turnsOf("start") {
			if tr.UUID == "" {
				return true
			}
		}
		return false
	}, "the app's own turn begun")
	r.stays(t, c, "A-6 during the app's turn")
	r.release("release-native")
	if got := r.settled(c, 40*time.Second); got.State != "done" {
		t.Fatalf("NEXTMODEL_PRODUCT_FAILURE: the change applies at the end of the app-started turn: %+v", got)
	}
	r.waitIdle(r.member, 40*time.Second)
	sw := r.switches()
	var nativeEnd int64
	for _, tr := range r.turnsOf("end") {
		if tr.UUID == "" {
			nativeEnd = tr.AtMs
		}
	}
	if len(sw) != 1 || nativeEnd == 0 || sw[0].AtMs < nativeEnd {
		t.Errorf("NEXTMODEL_PRODUCT_FAILURE: one switch, written after the app's own turn ended: switches %+v, its end %d", sw, nativeEnd)
	}
	r.wantPair(t, "haiku", "", "A-6 after the change")
}

// Fixture control (passes on the base): an idle change applies at once, the fake
// reports the new model for the next turn, and a held turn ends on release with its
// own model.
func TestNextmodelFixtureControl(t *testing.T) {
	r := newNmRoom(t)
	r.hold("(HOLD)")
	r.release("release-" + r.member)
	r.waitIdle(r.member, 40*time.Second)
	if ends := r.turnsOf("end"); len(ends) != 1 || ends[0].Model != "sonnet" {
		t.Fatalf("fixture control: the released turn ends on sonnet: %+v", r.turns())
	}
	c := r.change("haiku", nil)
	if got := r.settled(c, 40*time.Second); got.State != "done" {
		t.Fatalf("fixture control: an idle change ends done: %+v", got)
	}
	if sw := r.switches(); len(sw) != 1 || sw[0].Model != "haiku" || sw[0].TurnOpen {
		t.Errorf("fixture control: one switch to haiku with no turn open: %+v", sw)
	}
	r.wantPair(t, "haiku", "", "fixture control")
	if m := r.nextTurnModel(t); m != "haiku" {
		t.Errorf("fixture control: the next turn runs on haiku, got %q", m)
	}
}
