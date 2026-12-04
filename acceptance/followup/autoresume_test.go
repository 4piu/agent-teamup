//go:build acceptance && p6one

package followup

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// AUTORESUME (AT-291, implementation/2026-11-05-autoresume-usage-limit-wait-and-
// resume-contract-claude.md §Acceptance A-1 to A-7 and A-9; A-8 is Tess's page and
// CLI case, A-10 the install rehearsal, A-11 and A-12 the developers' unit tests,
// A-13 the conformance case). The real core and the real session-manager host with
// `claude` replaced by fake-claude, scripted from the F-LIMIT and F-STOP records:
// a refused turn writes the recorded synthetic transcript record (error
// rate_limit, with resetsAt) and ends as a normal result; a free turn ends as
// usual. records/limit-<member>.json steers it: {"resets_at": epoch seconds or 0,
// "until_ms": refuse while the clock is before this epoch millisecond,
// "refuse_count": refuse this many more turns}. Landed frames are read from
// records/by-member/<member>/user-*.json.
//
// A refused turn is made by sending the worker one mail (the trigger). "The page
// shows" in A-1 and A-3 is read from the room's worker record, which the page
// renders (Tess's A-8 reads the page itself).
//
// Run: go test -tags 'acceptance p6one' -count=1 -timeout 40m -v -run '^TestAutoresume' ./acceptance/followup

const (
	arNote   = "Your usage limit has reset. Carry on with the work you were doing when it stopped."
	arReason = "Claude Code reached its usage limit."
	arRefuse = "The worker is waiting for its usage limit to reset. Press Try now, or stop it first."
	arNoTask = "The worker has no task running."
)

type arWorker struct {
	State     string  `json:"state"`
	SubState  *string `json:"sub_state"`
	Reason    *string `json:"reason"`
	ResumesAt *string `json:"resumes_at"`
}

func (r *csRoom) arWorker(member string) arWorker {
	r.f.t.Helper()
	var doc struct {
		Worker *arWorker `json:"worker"`
	}
	r.f.do(http.MethodGet, "/v1/members/"+member, r.owner, nil).decode(r.f.t, &doc)
	if doc.Worker == nil {
		return arWorker{}
	}
	return *doc.Worker
}

func (w arWorker) resumes() time.Time {
	if w.ResumesAt == nil {
		return time.Time{}
	}
	at, _ := time.Parse(time.RFC3339Nano, *w.ResumesAt)
	return at
}

// arControl writes the fake app's limit control for one member.
func (r *csRoom) arControl(member string, resetsAt time.Time, refuseUntil time.Time, count int) {
	r.f.t.Helper()
	c := map[string]any{"resets_at": 0, "until_ms": 0, "refuse_count": count}
	if !resetsAt.IsZero() {
		c["resets_at"] = resetsAt.Unix()
	}
	if !refuseUntil.IsZero() {
		c["until_ms"] = refuseUntil.UnixMilli()
	}
	raw, _ := json.Marshal(c)
	if err := os.WriteFile(filepath.Join(r.records, "limit-"+member+".json"), raw, 0o600); err != nil {
		r.f.t.Fatal(err)
	}
}

type arFrame struct {
	At   time.Time
	Text string
}

// arFrames are the user frames the app of member took, oldest first.
func (r *csRoom) arFrames(member string) []arFrame {
	files, _ := filepath.Glob(filepath.Join(r.records, "by-member", member, "user-*.json"))
	sort.Strings(files)
	var out []arFrame
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var fr struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &fr) != nil {
			continue
		}
		text := string(fr.Message.Content)
		var s string
		if json.Unmarshal(fr.Message.Content, &s) == nil {
			text = s
		} else {
			var parts []struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(fr.Message.Content, &parts) == nil {
				var b strings.Builder
				for _, p := range parts {
					b.WriteString(p.Text)
				}
				text = b.String()
			}
		}
		ns, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(file), "user-"), ".json"), 10, 64)
		out = append(out, arFrame{At: time.Unix(0, ns), Text: text})
	}
	return out
}

// arTimes are the epoch milliseconds in the control records the fake wrote for member
// ("limited" refusals or "result" free turns), oldest first.
func (r *csRoom) arTimes(kind, member string) []time.Time {
	files, _ := filepath.Glob(filepath.Join(r.records, kind+"-"+member+"-*.json"))
	sort.Strings(files)
	var out []time.Time
	for _, file := range files {
		raw, _ := os.ReadFile(file)
		var rec struct {
			AtMs int64 `json:"at_ms"`
		}
		if json.Unmarshal(raw, &rec) == nil {
			out = append(out, time.UnixMilli(rec.AtMs))
		}
	}
	return out
}

func (r *csRoom) waitLimited(member string, within time.Duration) arWorker {
	r.f.t.Helper()
	var w arWorker
	r.f.waitFor(within, func() bool { w = r.arWorker(member); return w.State == "limited" }, "the worker reaching limited")
	return w
}

// arTrigger sends one mail and waits until the app has refused its turn, then until the
// room shows the worker limited, returning the worker record and the time it was first seen.
func (r *csRoom) arTrigger(t *testing.T, member, text string) (arWorker, time.Duration) {
	t.Helper()
	before := len(r.arTimes("limited", member))
	r.mail(member, text)
	r.f.waitFor(60*time.Second, func() bool { return len(r.arTimes("limited", member)) > before }, "the app refusing the trigger turn")
	refused := r.arTimes("limited", member)[before]
	var w arWorker
	r.f.waitFor(10*time.Second, func() bool { w = r.arWorker(member); return w.State == "limited" }, "CLAUDE_LIMITED: the room showing the worker limited")
	return w, time.Since(refused)
}

func (r *csRoom) arWaitFrame(t *testing.T, member string, n int, within time.Duration, what string) []arFrame {
	t.Helper()
	var got []arFrame
	r.f.waitFor(within, func() bool { got = r.arFrames(member); return len(got) >= n }, what)
	return got
}

func (r *csRoom) arStartRoom(t *testing.T, retryMs int) *csRoom {
	t.Helper()
	room := newCsRoom(t)
	if retryMs > 0 {
		// the setting is written to the host's section and applied by a reload
		raw := room.f.readCfg("plugins/" + sessionManagerID + ".json")
		var section map[string]any
		_ = json.Unmarshal([]byte(raw), &section)
		section["limit_retry_interval_ms"] = retryMs
		out, _ := json.Marshal(section)
		room.f.writeCfg("plugins/"+sessionManagerID+".json", string(out))
		if text, code := room.f.reload(); code != 0 {
			t.Fatalf("AUTORESUME_PRODUCT_FAILURE: the setting limit_retry_interval_ms is not accepted by the host's configuration: %d\n%s", code, text)
		}
	}
	return room
}

// outcome of a command sent to a worker: the state or refusal status and its text.
func (r *csRoom) arCommand(member, kind string, args map[string]any) (status int, state, text string) {
	r.f.t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	res := r.f.do(http.MethodPost, "/v1/workers/"+member+"/commands", r.owner, map[string]any{"kind": kind, "idempotency_key": "ar-" + kind + "-" + randomHex32()[:8], "args": args})
	if res.Status == http.StatusCreated {
		var c p6Command
		res.decode(r.f.t, &c)
		if c.State == "pending" {
			c = r.waitCommand(member, c.CommandID, 40*time.Second)
		}
		if c.ResultText != nil {
			text = *c.ResultText
		}
		return res.Status, c.State, text
	}
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(res.Body, &e)
	return res.Status, "refused", e.Error.Message
}

// A-1 (L-1 to L-4, L-10, L-15; journey, the 28 October failure): a turn is refused with
// resetsAt 90 s away; three mails arrive during the wait. The room shows limited with
// resumes_at at the reset within 1 s; nothing lands while limited; at the reset the app
// receives exactly the note, then the three mails in one batch, each taken once; the
// worker ends running idle.
func TestAutoresumeA1LimitWaitAndResume(t *testing.T) {
	r := newCsRoom(t)
	m := r.worker("ar-a1")
	reset := time.Now().Add(100 * time.Second).Truncate(time.Second)
	r.arControl(m, reset, reset, 0)
	w, shown := r.arTrigger(t, m, "ar-a1 the trigger mail")
	if shown > 1250*time.Millisecond {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: the room showed the worker limited %s after the app refused the turn, want within 1 s", shown)
	}
	if w.SubState != nil || w.ResumesAt == nil || w.Reason == nil || *w.Reason != arReason {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: limited worker record: %+v (reason %v), want sub_state null, resumes_at set, reason %q", w, w.Reason, arReason)
	}
	if d := w.resumes().Sub(reset); d < -time.Second || d > time.Second {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: resumes_at %v is %s from the reset %v, want within 1 s", w.ResumesAt, d, reset)
	}
	var mails []string
	for i := 1; i <= 3; i++ {
		mails = append(mails, r.mail(m, fmt.Sprintf("ar-a1 (MAIL%d) held while limited", i)))
	}
	time.Sleep(20 * time.Second) // well past the 5 s mail delay
	if n := len(r.arFrames(m)); n != 1 {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: %d frames reached the app during the wait, want only the trigger's", n)
	}
	if got := r.arWorker(m); got.State != "limited" {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: the worker is %q during the wait, want limited", got.State)
	}
	frames := r.arWaitFrame(t, m, 3, time.Until(reset)+40*time.Second, "the note and then the three mails reach the app after the reset")
	if frames[1].Text != arNote {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: the first frame after the reset is %q, want exactly the note %q", frames[1].Text, arNote)
	}
	if frames[1].At.Before(reset.Add(-500 * time.Millisecond)) {
		t.Errorf("the note landed at %s, before the reset %s", frames[1].At.Format(time.RFC3339Nano), reset.Format(time.RFC3339Nano))
	}
	for i := 1; i <= 3; i++ {
		if !strings.Contains(frames[2].Text, fmt.Sprintf("(MAIL%d)", i)) {
			t.Errorf("AUTORESUME_PRODUCT_FAILURE: mail %d is not in the batch after the note: %q", i, frames[2].Text)
		}
	}
	for _, id := range mails {
		r.waitSeenBy(id, m, 40*time.Second)
	}
	r.waitIdle(m, 30*time.Second)
	time.Sleep(3 * time.Second)
	if n := len(r.arFrames(m)); n != 3 {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: %d frames in total, want 3 (trigger, note, one batch; nothing taken twice)", n)
	}
}

// A-2 (L-1, L-3; failure): no resetsAt and limit_retry_interval_ms 60 000; the app refuses
// the first note and is free for the second. The first note comes about 60 s after the
// limit, the worker is limited again with a new resumes_at, the second note about 60 s
// later, then mail flows.
func TestAutoresumeA2RetryInterval(t *testing.T) {
	r := (&csRoom{}).arStartRoom(t, 60000)
	m := r.worker("ar-a2")
	r.arControl(m, time.Time{}, time.Time{}, 2) // the trigger and the first note
	w, _ := r.arTrigger(t, m, "ar-a2 the trigger mail")
	limitedAt := r.arTimes("limited", m)[0]
	if d := w.resumes().Sub(limitedAt) - 60*time.Second; d < -3*time.Second || d > 3*time.Second {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: first resumes_at %v is %s from the refusal plus 60 s, want within 3 s", w.ResumesAt, d)
	}
	frames := r.arWaitFrame(t, m, 2, 90*time.Second, "the first note")
	if frames[1].Text != arNote {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: the first retry frame is %q, want the note", frames[1].Text)
	}
	if d := frames[1].At.Sub(limitedAt) - 60*time.Second; d < -5*time.Second || d > 8*time.Second {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: the first note came %s from the expected 60 s", d)
	}
	r.f.waitFor(20*time.Second, func() bool { return len(r.arTimes("limited", m)) == 2 && r.arWorker(m).State == "limited" }, "the worker limited again after the refused note")
	second := r.arWorker(m)
	if second.ResumesAt == nil || !second.resumes().After(w.resumes()) {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: the second resumes_at %v does not move past the first %v", second.ResumesAt, w.ResumesAt)
	}
	frames = r.arWaitFrame(t, m, 3, 90*time.Second, "the second note")
	if frames[2].Text != arNote {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: the second retry frame is %q, want the note", frames[2].Text)
	}
	if d := frames[2].At.Sub(frames[1].At) - 60*time.Second; d < -6*time.Second || d > 8*time.Second {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: the second note came %s from 60 s after the first", d)
	}
	r.waitIdle(m, 30*time.Second)
	next := r.mail(m, "ar-a2 mail after the limit")
	r.waitSeenBy(next, m, 40*time.Second)
}

// A-3 (L-6, L-15; journey): the reset is an hour away and the person presses Try now:
// the note lands within 1 s and the command ends done.
func TestAutoresumeA3TryNow(t *testing.T) {
	r := newCsRoom(t)
	m := r.worker("ar-a3")
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	r.arControl(m, reset, reset, 0)
	r.arTrigger(t, m, "ar-a3 the trigger mail")
	r.arControl(m, time.Time{}, time.Time{}, 0) // the account is free when the note arrives
	began := time.Now()
	status, state, text := r.arCommand(m, "start", nil)
	if status != http.StatusCreated || state != "done" {
		t.Fatalf("AUTORESUME_PRODUCT_FAILURE: Try now (start on a limited worker): status %d, state %q, text %q, want 201 and done", status, state, text)
	}
	if d := time.Since(began); d > time.Second+250*time.Millisecond {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: Try now took %s to end done, want within 1 s (L-6: done at once)", d)
	}
	frames := r.arWaitFrame(t, m, 2, 5*time.Second, "the note")
	if frames[1].Text != arNote {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: the frame after Try now is %q, want the note", frames[1].Text)
	}
	if d := frames[1].At.Sub(began); d > time.Second+500*time.Millisecond {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: the note landed %s after Try now, want within 1 s", d)
	}
	r.waitIdle(m, 30*time.Second)
}

// A-4 (L-7; seam): two managed Claude workers on one host. A is limited (reset an
// hour away); B ends a free turn. A's note lands within 1 s of B's turn end.
func TestAutoresumeA4AccountFreeAgain(t *testing.T) {
	r := newCsRoom(t)
	a := r.worker("ar-a4-a")
	b := r.worker("ar-a4-b")
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	r.arControl(a, reset, reset, 0)
	r.arTrigger(t, a, "ar-a4 the trigger mail for A")
	time.Sleep(3 * time.Second)
	if n := len(r.arFrames(a)); n != 1 {
		t.Fatalf("fixture precondition: %d frames reached A before B's turn, want 1", n)
	}
	mail := r.mail(b, "ar-a4 a free turn for B")
	r.waitSeenBy(mail, b, 40*time.Second)
	var ended time.Time
	r.f.waitFor(20*time.Second, func() bool {
		if got := r.arTimes("result", b); len(got) > 0 {
			ended = got[len(got)-1]
			return true
		}
		return false
	}, "B's turn ending")
	frames := r.arWaitFrame(t, a, 2, 10*time.Second, "A's note after B's turn end")
	if frames[1].Text != arNote {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: A's second frame is %q, want the note", frames[1].Text)
	}
	if d := frames[1].At.Sub(ended); d > time.Second {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: A's note landed %s after B's turn ended, want within 1 s", d)
	}
}

// A-5 (L-9; failure, restart): the host restarts while a worker is limited (reset in
// 2 min). Afterwards the worker is limited with the same resumes_at and its process is
// not started; at the reset it starts, joins and receives the note.
func TestAutoresumeA5HostRestart(t *testing.T) {
	r := newCsRoom(t)
	m := r.worker("ar-a5")
	reset := time.Now().Add(130 * time.Second).Truncate(time.Second)
	r.arControl(m, reset, reset, 0)
	before, _ := r.arTrigger(t, m, "ar-a5 the trigger mail")
	launches := len(r.launches())
	old := r.launches()[0].PID
	t.Cleanup(func() { killPIDs(old) })
	hosts := arProcesses(r.f.root, "teamup-session-manager")
	if len(hosts) == 0 {
		t.Fatalf("fixture precondition: the host process runs")
	}
	for _, pid := range hosts {
		id, _, _ := strings.Cut(pid, " ")
		n, _ := strconv.Atoi(id)
		killPIDs(n)
	}
	r.f.waitFor(90*time.Second, func() bool {
		res := r.f.do(http.MethodGet, "/v1/hosts", r.owner, nil)
		return res.Status == http.StatusOK && strings.Contains(string(res.Body), `"online"`) || len(arProcesses(r.f.root, "teamup-session-manager")) > 0
	}, "the host restarted")
	time.Sleep(5 * time.Second)
	after := r.arWorker(m)
	if after.State != "limited" || after.ResumesAt == nil || *after.ResumesAt != *before.ResumesAt {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: after the host restart the worker is %q resumes_at %v, want limited with %v", after.State, after.ResumesAt, before.ResumesAt)
	}
	if n := len(r.launches()); n != launches {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: %d app launches after the restart before the reset, want %d (the process stays down)", n, launches)
	}
	frames := r.arWaitFrame(t, m, 2, time.Until(reset)+60*time.Second, "the note after the reset")
	if frames[1].Text != arNote {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: the frame after the reset is %q, want the note", frames[1].Text)
	}
	if n := len(r.launches()); n != launches+1 {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: %d app launches at the reset, want %d (one start)", n, launches+1)
	}
	r.owner = r.f.operator() // the session sat unused while the file records were awaited
	deadline := time.Now().Add(30 * time.Second)
	for !r.llWorker(m).idle() {
		if time.Now().After(deadline) {
			t.Fatalf("AUTORESUME_PRODUCT_FAILURE: the worker is not running and idle 30 s after the note: %s", r.f.do(http.MethodGet, "/v1/members/"+m, r.owner, nil).Body)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// A-6 (L-5; failure): the app exits while the worker is limited. The worker never shows
// recovering and nothing restarts before resumes_at; at it the app starts, joins and
// receives the note.
func TestAutoresumeA6AppExitsWhileLimited(t *testing.T) {
	r := newCsRoom(t)
	m := r.worker("ar-a6")
	reset := time.Now().Add(100 * time.Second).Truncate(time.Second)
	r.arControl(m, reset, reset, 0)
	r.arTrigger(t, m, "ar-a6 the trigger mail")
	launches := len(r.launches())
	watch := r.watchStates(m)
	killPIDs(r.launches()[0].PID)
	time.Sleep(30 * time.Second)
	if n := len(r.launches()); n != launches {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: %d launches before resumes_at after the app exited, want %d", n, launches)
	}
	if got := r.arWorker(m); got.State != "limited" {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: the worker is %q after the app exited, want limited", got.State)
	}
	frames := r.arWaitFrame(t, m, 2, time.Until(reset)+60*time.Second, "the note after the reset")
	if frames[1].Text != arNote {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: the frame after the reset is %q, want the note", frames[1].Text)
	}
	r.waitIdle(m, 30*time.Second)
	for _, s := range watch() {
		if strings.HasPrefix(s, "recovering") {
			t.Errorf("AUTORESUME_PRODUCT_FAILURE: the worker showed %q", s)
		}
	}
	if n := len(r.launches()); n != launches+1 {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: %d launches in total, want %d", n, launches+1)
	}
}

// A-6b (L-5a; failure): the resume's start fails three times before the note. The worker
// stays limited throughout (never recovering); the starts follow the backoff, about
// 1, 2 and 4 s apart; the note lands once, after the join.
func TestAutoresumeA6bResumeStartFails(t *testing.T) {
	r := newCsRoom(t)
	m := r.worker("ar-a6b")
	reset := time.Now().Add(60 * time.Second).Truncate(time.Second)
	r.arControl(m, reset, reset, 0)
	r.arTrigger(t, m, "ar-a6b the trigger mail")
	killPIDs(r.launches()[0].PID)
	time.Sleep(2 * time.Second)
	if err := os.WriteFile(filepath.Join(r.records, "startfail-"+m+".json"), []byte("3"), 0o600); err != nil {
		t.Fatal(err)
	}
	watch := r.watchStates(m)
	launched := func() []time.Time {
		files, _ := filepath.Glob(filepath.Join(r.records, "launch-*.json"))
		sort.Strings(files)
		var out []time.Time
		for _, file := range files {
			raw, _ := os.ReadFile(file)
			var l struct {
				Env map[string]string `json:"env"`
				At  string            `json:"at"`
			}
			if json.Unmarshal(raw, &l) == nil && l.Env["TEAMUP_MANAGED_MEMBER"] == m {
				at, _ := time.Parse(time.RFC3339Nano, l.At)
				out = append(out, at)
			}
		}
		return out
	}
	r.f.waitFor(time.Until(reset)+60*time.Second, func() bool { return len(launched()) >= 5 }, "the fifth launch: the failed starts and the one that joins")
	frames := r.arWaitFrame(t, m, 2, 30*time.Second, "the note after the join")
	if frames[1].Text != arNote {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: the frame after the join is %q, want the note", frames[1].Text)
	}
	at := launched()
	for i, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
		got := at[i+2].Sub(at[i+1])
		if got < want-300*time.Millisecond || got > want+1500*time.Millisecond {
			t.Errorf("AUTORESUME_PRODUCT_FAILURE: start %d followed start %d by %s, want about %s (backoff)", i+3, i+2, got, want)
		}
	}
	r.waitIdle(m, 30*time.Second)
	for _, s := range watch() {
		if strings.HasPrefix(s, "recovering") {
			t.Errorf("AUTORESUME_PRODUCT_FAILURE: the worker showed %q", s)
		}
	}
	time.Sleep(3 * time.Second)
	if n := len(r.arFrames(m)); n != 2 {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: %d frames in total, want 2 (trigger, then the note once)", n)
	}
}

// A-7 (L-8; failure) and AT-508 LM-1/LM-2: clear, compact and stop_task on a
// limited worker give the exact refusal texts; change_model applies and retries
// at once; stop ends stopped with resumes_at null.
func TestAutoresumeA7CommandsWhileLimited(t *testing.T) {
	r := newCsRoom(t)
	m := r.worker("ar-a7")
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	r.arControl(m, reset, reset, 0)
	r.arTrigger(t, m, "ar-a7 the trigger mail")
	for _, c := range []struct {
		kind string
		args map[string]any
		text string
	}{
		{"clear", nil, arRefuse},
		{"compact", nil, arRefuse},
		{"stop_task", nil, arNoTask},
	} {
		status, state, text := r.arCommand(m, c.kind, c.args)
		if state == "done" || text != c.text {
			t.Errorf("AUTORESUME_PRODUCT_FAILURE: %s on a limited worker: status %d, state %q, text %q, want a refusal with %q", c.kind, status, state, text, c.text)
		}
		if got := r.arWorker(m); got.State != "limited" {
			t.Errorf("AUTORESUME_PRODUCT_FAILURE: the worker is %q after the refused %s, want limited", got.State, c.kind)
		}
	}
	r.arControl(m, time.Time{}, time.Time{}, 0) // the new model's immediate retry is free
	began := time.Now()
	status, state, text := r.arCommand(m, "change_model", map[string]any{"model": "haiku", "effort": nil})
	if status != http.StatusCreated || state != "done" {
		t.Fatalf("AT508_PRODUCT_FAILURE: change_model on a limited worker: status %d, state %q, text %q, want 201 and done", status, state, text)
	}
	frames := r.arWaitFrame(t, m, 2, 5*time.Second, "the immediate retry after the model change")
	if frames[1].Text != arNote {
		t.Errorf("AT508_PRODUCT_FAILURE: the frame after change_model is %q, want the retry note %q", frames[1].Text, arNote)
	}
	if d := frames[1].At.Sub(began); d > time.Second+500*time.Millisecond {
		t.Errorf("AT508_PRODUCT_FAILURE: the retry note landed %s after change_model, want within 1 s", d)
	}
	r.waitIdle(m, 30*time.Second)
	if got := r.p6RealHost.worker(m); got == nil || got.Model == nil || *got.Model != "haiku" || got.Effort != nil {
		t.Errorf("AT508_PRODUCT_FAILURE: the committed pair after change_model is %+v, want haiku with no effort", got)
	}
	status, state, text = r.arCommand(m, "stop", nil)
	if status != http.StatusCreated || state != "done" {
		t.Fatalf("AUTORESUME_PRODUCT_FAILURE: stop on a limited worker: status %d, state %q, text %q, want done", status, state, text)
	}
	r.f.waitFor(20*time.Second, func() bool { return r.arWorker(m).State == "stopped" }, "the worker stopped")
	if got := r.arWorker(m); got.ResumesAt != nil {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: resumes_at is %v on a stopped worker, want null", *got.ResumesAt)
	}
}

var arDeadlineRE = regexp.MustCompile(`limit reached, resumes (\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d))`)

// A-9 (L-13; failure): a request to a limited worker passes its reply deadline: the
// notice to the sender names "limit reached, resumes <time>" with the worker's resumes_at.
func TestAutoresumeA9ReplyDeadlineNames(t *testing.T) {
	r := newCsRoom(t)
	m := r.worker("ar-a9")
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	r.arControl(m, reset, reset, 0)
	w, _ := r.arTrigger(t, m, "ar-a9 the trigger mail")
	person := r.f.sender()
	res := r.f.do(http.MethodPost, "/v1/messages", person, map[string]any{"channel_id": r.channel, "recipient_member_ids": []string{m}, "priority": "normal",
		"content": map[string]any{"format": "text/plain", "text": "ar-a9 a request that needs a reply"}, "reply_within_ms": 15000})
	if res.Status != http.StatusCreated {
		t.Fatalf("fixture precondition: the request answered %d %s", res.Status, res.Body)
	}
	var found string
	r.f.waitFor(60*time.Second, func() bool {
		for _, text := range r.f.messageTexts(person) {
			if strings.Contains(text, "No reply from") && strings.Contains(text, "ar-a9 a request") {
				found = text
				return true
			}
		}
		return false
	}, "the sender's deadline notice")
	match := arDeadlineRE.FindStringSubmatch(found)
	if match == nil {
		t.Fatalf("AUTORESUME_PRODUCT_FAILURE: the deadline notice does not name `limit reached, resumes <time>`: %q", found)
	}
	at, _ := time.Parse(time.RFC3339Nano, match[1])
	if d := at.Sub(w.resumes()); d < -time.Second || d > time.Second {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: the notice names %s, the worker's resumes_at is %v", match[1], w.ResumesAt)
	}
}

func killPIDs(pids ...int) {
	for _, pid := range pids {
		if pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// arProcesses lists "pid cmdline" for processes whose command line holds every part.
func arProcesses(parts ...string) []string {
	entries, _ := os.ReadDir("/proc")
	var out []string
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || len(raw) == 0 {
			continue
		}
		line := strings.ReplaceAll(strings.TrimRight(string(raw), "\x00"), "\x00", " ")
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(line, p)
		}
		if ok {
			out = append(out, e.Name()+" "+line)
		}
	}
	return out
}

// Fixture self-check (no product, no room): a refused turn writes the recorded
// synthetic transcript record with resetsAt and ends as a normal result; the next
// free turn writes its result record and carries the scripted rate_limit_event.
func TestAutoresumeFixtureSelfCheck(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(f.root, "fakeclaude")
	bin := filepath.Join(dir, "claude")
	f.goBuildTagged(".", bin, "./acceptance/followup/fake-claude", "acceptance")
	records := filepath.Join(dir, "records")
	_ = os.MkdirAll(records, 0o700)
	reset := time.Now().Add(time.Hour).Unix()
	_ = os.WriteFile(filepath.Join(records, "limit-mem_x.json"), []byte(fmt.Sprintf(`{"resets_at":%d,"refuse_count":1}`, reset)), 0o600)
	_ = os.WriteFile(filepath.Join(records, "ratelimit-events.json"), []byte(fmt.Sprintf(`{"five_hour":0.06,"seven_day":0.17,"resets_5h":%d,"resets_7d":%d}`, reset, reset+86400)), 0o600)
	cfg := filepath.Join(f.root, "claude-config")
	cmd := exec.Command(bin, "--session-id", "00000000-0000-4000-8000-000000000002")
	cmd.Dir = f.root
	cmd.Env = append(os.Environ(), "TEAMUP_MANAGED_MEMBER=mem_x", "CLAUDE_CONFIG_DIR="+cfg)
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	lines := make(chan map[string]any, 64)
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			var v map[string]any
			if json.Unmarshal(sc.Bytes(), &v) == nil {
				lines <- v
			}
		}
	}()
	send := func(uuid, text string) {
		raw, _ := json.Marshal(map[string]any{"type": "user", "uuid": uuid, "message": map[string]any{"role": "user", "content": text}})
		_, _ = stdin.Write(append(raw, '\n'))
	}
	collect := func(wait time.Duration) (results int, events []map[string]any) {
		deadline := time.After(wait)
		for {
			select {
			case v := <-lines:
				switch v["type"] {
				case "result":
					results++
					if results >= 1 {
						deadline = time.After(500 * time.Millisecond)
					}
				case "rate_limit_event":
					events = append(events, v)
				}
			case <-deadline:
				return
			}
		}
	}
	send("11111111-1111-4111-8111-111111111111", "first")
	if n, ev := collect(5 * time.Second); n != 1 || len(ev) != 0 {
		t.Errorf("refused turn: %d results, %d rate_limit_event frames, want 1 and 0", n, len(ev))
	}
	var transcript []byte
	_ = filepath.Walk(cfg, func(p string, info os.FileInfo, err error) error {
		if err == nil && strings.HasSuffix(p, ".jsonl") {
			transcript, _ = os.ReadFile(p)
		}
		return nil
	})
	for _, want := range []string{`"error":"rate_limit"`, `"apiError":"usage_limit_reached"`, `"isApiErrorMessage":true`, `synthetic`, fmt.Sprintf(`"resetsAt":%d`, reset)} {
		if !strings.Contains(string(transcript), want) {
			t.Errorf("the transcript lacks %s: %s", want, transcript)
		}
	}
	if got := (&csRoom{p6RealHost: &p6RealHost{records: records}}).arTimes("limited", "mem_x"); len(got) != 1 {
		t.Errorf("limited records: %d, want 1", len(got))
	}
	send("22222222-2222-4222-8222-222222222222", "second")
	n, ev := collect(5 * time.Second)
	if n != 1 || len(ev) != 1 {
		t.Fatalf("free turn: %d results, %d rate_limit_event frames, want 1 and 1", n, len(ev))
	}
	if raw, _ := json.Marshal(ev[0]); !strings.Contains(string(raw), `"utilization":0.06`) || !strings.Contains(string(raw), `"seven_day"`) {
		t.Errorf("rate_limit_event frame lacks the scripted windows: %s", raw)
	}
	if got := (&csRoom{p6RealHost: &p6RealHost{records: records}}).arTimes("result", "mem_x"); len(got) != 1 {
		t.Errorf("result records: %d, want 1", len(got))
	}
	for _, i := range []int{1, 2} {
		if m, _ := filepath.Glob(filepath.Join(records, "by-member", "mem_x", "user-*.json")); len(m) != 2 && i == 1 {
			t.Errorf("per-member frame records: %d, want 2", len(m))
		}
	}
}

// A-13 (Interfaces; conformance): the interface files carry the new wire shape and a
// real limited worker's document conforms to the Worker schema of openapi-v1.json.
// WorkerReport and Worker: state has limited; resumes_at and limits are required;
// quota is gone; limits holds at most 8 RuntimeLimitWindow objects.
func TestAutoresumeA13WireConformance(t *testing.T) {
	r := newCsRoom(t)
	root := r.f.repoRoot()
	raw, err := os.ReadFile(filepath.Join(root, "protocol", "openapi-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Components struct {
			Schemas map[string]map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"WorkerReport", "Worker"} {
		sc := spec.Components.Schemas[name]
		if sc == nil {
			t.Fatalf("fixture precondition: openapi-v1.json has no %s schema", name)
		}
		props, _ := sc["properties"].(map[string]any)
		state, _ := props["state"].(map[string]any)
		enum, _ := json.Marshal(state["enum"])
		if !bytes.Contains(enum, []byte(`"limited"`)) {
			t.Errorf("AUTORESUME_PRODUCT_FAILURE: %s.state enum is %s, want it to include limited", name, enum)
		}
		req, _ := json.Marshal(sc["required"])
		for _, field := range []string{"resumes_at", "limits"} {
			if !bytes.Contains(req, []byte(`"`+field+`"`)) {
				t.Errorf("AUTORESUME_PRODUCT_FAILURE: %s requires %s, want %s required", name, req, field)
			}
		}
		if _, has := props["quota"]; has {
			t.Errorf("AUTORESUME_PRODUCT_FAILURE: %s still has the retired quota property", name)
		}
		if lim, _ := props["limits"].(map[string]any); lim != nil {
			if max, _ := lim["maxItems"].(float64); max != 8 {
				t.Errorf("AUTORESUME_PRODUCT_FAILURE: %s.limits maxItems is %v, want 8", name, lim["maxItems"])
			}
		}
	}
	yamlRaw, err := os.ReadFile(filepath.Join(root, "protocol", "p6-1.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	yaml := string(yamlRaw)
	for _, name := range []string{"WorkerReport", "Worker"} {
		m := regexp.MustCompile(`(?s)\n    ` + name + `:\n(.*?)(?:\n    [A-Z][A-Za-z]*:\n|\z)`).FindStringSubmatch(yaml)
		if m == nil {
			t.Fatalf("fixture precondition: p6-1.yaml has no %s", name)
		}
		block := m[1]
		if !strings.Contains(block, "limited") || !strings.Contains(block, "resumes_at") || strings.Contains(block, "quota") {
			t.Errorf("AUTORESUME_PRODUCT_FAILURE: p6-1.yaml %s must list limited and resumes_at and carry no quota", name)
		}
	}
	// a real limited worker's member document conforms to the Worker schema
	m := r.worker("ar-a13")
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	r.arControl(m, reset, reset, 0)
	_ = os.WriteFile(filepath.Join(r.records, "ratelimit-events.json"), []byte(fmt.Sprintf(`{"five_hour":0.06,"seven_day":0.17,"resets_5h":%d,"resets_7d":%d}`, reset.Unix(), reset.Unix()+86400)), 0o600)
	r.mail(m, "ar-a13 a free turn first is not possible; this one is refused")
	r.waitLimited(m, 60*time.Second)
	var doc struct {
		Worker json.RawMessage `json:"worker"`
	}
	r.f.do(http.MethodGet, "/v1/members/"+m, r.owner, nil).decode(t, &doc)
	var root2 map[string]any
	_ = json.Unmarshal(raw, &root2)
	c := jsonschema.NewCompiler()
	if err := c.AddResource("openapi-v1.json", root2); err != nil {
		t.Fatal(err)
	}
	sch, err := c.Compile("openapi-v1.json#/components/schemas/Worker")
	if err != nil {
		t.Fatalf("fixture precondition: compile the Worker schema: %v", err)
	}
	var inst any
	_ = json.Unmarshal(doc.Worker, &inst)
	if err := sch.Validate(inst); err != nil {
		t.Errorf("AUTORESUME_PRODUCT_FAILURE: a limited worker's document does not conform to openapi-v1.json Worker: %v\n%s", err, doc.Worker)
	}
}
