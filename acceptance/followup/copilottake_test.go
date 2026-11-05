//go:build acceptance && p62a

package followup

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// COPILOTTAKE (AT-252) acceptance cases. A-4 runs the owner's signed-in Copilot
// through the recording wrapper (scratch folder, one account-listed model, the
// conversations the run creates removed at cleanup, AGENTS section 7).
//
// Run: go test -tags 'acceptance p62a' -count=1 -run '^TestCopilottake' -v ./acceptance/followup

// ctStream is the ACP stream the wrapper recorded, host-side view.
type ctUpdate struct {
	T   time.Time
	PID int
}

// updatesBetween lists Copilot's session/update notifications for process pid
// strictly between two instants.
func (r *p62bRoom) updatesBetween(pid int, from, to time.Time) []ctUpdate {
	var out []ctUpdate
	for _, l := range r.records() {
		if l.Ev != "from" || l.PID != pid {
			continue
		}
		var msg struct {
			Method string `json:"method"`
		}
		if json.Unmarshal([]byte(l.Line), &msg) != nil || msg.Method != "session/update" {
			continue
		}
		if l.T.After(from) && l.T.Before(to) {
			out = append(out, ctUpdate{l.T, l.PID})
		}
	}
	return out
}

var ctLandStarted = regexp.MustCompile(` land_started (bat_[0-9a-z]+), delivered through (\d+)$`)

// traceHas reports whether the member's connector trace holds a line matching re.
func (r *p62bRoom) traceHas(member string, re *regexp.Regexp) bool {
	raw, err := os.ReadFile(filepath.Join(r.f.teamup(), "logs", "connectors", member+".trace"))
	if err != nil {
		return false
	}
	for _, l := range strings.Split(string(raw), "\n") {
		if re.MatchString(l) {
			return true
		}
	}
	return false
}

// A-4 (B-1, B-3): land a message, then Stop current task before Copilot has
// answered. The turn ends with stopReason "cancelled". The message is Seen after
// the stop, the landing is settled in the delivery trace (land_started, or
// land_dropped), and the worker returns to running idle. Because the stop races
// Copilot's first output, up to four messages are tried until one turn ends
// cancelled with no session/update before the result; the case is inconclusive
// (a set-up failure, not a product result) if none does.
func TestCopilottakeA4StopBeforeOutput(t *testing.T) {
	r := newP62bRoom(t)
	if keep := os.Getenv("COPILOTTAKE_KEEP"); keep != "" {
		t.Cleanup(func() {
			if raw, err := os.ReadFile(r.teeLog); err == nil {
				_ = os.WriteFile(keep, raw, 0o600)
			}
		})
	}
	m, id := r.createCP("ct-a4")
	for attempt := 1; attempt <= 4; attempt++ {
		marker := "(CT-A4-" + string(rune('0'+attempt)) + ")"
		msg := r.post(m, marker+" Write a long poem about the sea, then end your turn.")
		sent := r.waitPrompt(id, marker, false, 120*time.Second)
		if c := r.run(m, "stop_task", nil, 60*time.Second); c.State != "done" {
			t.Fatalf("stop_task: %+v", c)
		}
		ended := r.waitPrompt(id, marker, true, 60*time.Second)
		if len(ended) != 1 {
			t.Fatalf("one landing: the host sent %d prompts holding %s", len(ended), marker)
		}
		p := ended[0]
		updates := r.updatesBetween(p.PID, sent[0].Sent, p.Done)
		t.Logf("attempt %d: prompt sent %s, ended %s with stopReason %q, %d session/update before the result", attempt, p.Sent.Format(time.RFC3339Nano), p.Done.Format(time.RFC3339Nano), p.Stop, len(updates))
		r.waitSeen(msg, m, 30*time.Second)
		r.waitIdle(m, 60*time.Second)
		if p.Stop != "cancelled" || len(updates) > 0 {
			continue // Copilot answered first: B-1 holds by the update; try again for the quiet case
		}
		if !r.traceHas(m, ctLandStarted) {
			t.Errorf("COPILOTTAKE_PRODUCT_FAILURE: the quiet cancelled turn left no land_started in the delivery trace")
		}
		return
	}
	t.Fatalf("COPILOTTAKE_SETUP_FAILURE: in four tries Copilot always produced output before the stop, so the quiet cancelled turn was never reached")
}

// ---- A-1 to A-3: a model-free ACP fake in place of Copilot ------------------

var ctBatchRE = regexp.MustCompile(`batch (bat_[0-9a-z]+)`)

// newCopilotFakeRoom is the P6-2b room whose recording wrapper runs
// acceptance/followup/fake-copilot-acp instead of the owner's Copilot, and a
// managed Copilot worker created against it.
func newCopilotFakeRoom(t *testing.T, name string) (*p62bRoom, string, string) {
	t.Helper()
	r := newP62bRoom(t)
	fake := filepath.Join(r.wrapDir, "fake-copilot-acp")
	r.f.goBuildTagged(".", fake, "./acceptance/followup/fake-copilot-acp", "acceptance")
	if err := os.WriteFile(filepath.Join(r.wrapDir, "tee.real"), []byte(fake), 0o600); err != nil {
		t.Fatal(err)
	}
	m, id := r.createCP(name)
	return r, m, id
}

// traceLines returns the lines of one delivery trace file that match re.
func (r *p62bRoom) traceLines(rel string, re *regexp.Regexp) []string {
	raw, err := os.ReadFile(filepath.Join(r.f.teamup(), "logs", filepath.FromSlash(rel)))
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(string(raw), "\n") {
		if re.MatchString(l) {
			out = append(out, l)
		}
	}
	return out
}

func traceTime(t *testing.T, line string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, strings.SplitN(line, " ", 2)[0])
	if err != nil {
		t.Fatalf("trace line has no time: %q", line)
	}
	return at
}

// seenAt is the time the worker saw the message, zero while it hasn't.
func (r *p62bRoom) seenAt(messageID, member string) time.Time {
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
		return time.Time{}
	}
	states := doc.ReadState
	if len(states) == 0 {
		states = doc.Message.ReadState
	}
	for _, s := range states {
		if s.MemberID == member && s.SeenAt != nil {
			at, _ := time.Parse(time.RFC3339Nano, *s.SeenAt)
			return at
		}
	}
	return time.Time{}
}

// A-1 (B-1, B-3): the landing's session/prompt returns cancelled, refusal or
// max_tokens with no session/update. land_started for that landing is traced
// within 1 s of the result, the message is Seen, and the worker stays running
// idle.
func TestCopilottakeA1QuietStopReasons(t *testing.T) {
	r, m, id := newCopilotFakeRoom(t, "ct-a1")
	for _, c := range []struct{ marker, stop string }{{"(CT-CANCELLED)", "cancelled"}, {"(CT-REFUSAL)", "refusal"}, {"(CT-MAXTOKENS)", "max_tokens"}} {
		msg := r.post(m, c.marker+" Do nothing.")
		got := r.waitPrompt(id, c.marker, true, 120*time.Second)
		if len(got) != 1 || got[0].Stop != c.stop {
			t.Fatalf("COPILOTTAKE_SETUP_FAILURE: the fake should end %s with %q: %+v", c.marker, c.stop, got)
		}
		batch := ctBatchRE.FindStringSubmatch(got[0].Text)
		if batch == nil {
			t.Fatalf("COPILOTTAKE_SETUP_FAILURE: no batch id in the landed prompt: %q", got[0].Text)
		}
		if n := len(r.updatesBetween(got[0].PID, got[0].Sent, got[0].Done)); n != 0 {
			t.Fatalf("COPILOTTAKE_SETUP_FAILURE: %d session/update before the result of %s", n, c.marker)
		}
		started := regexp.MustCompile(` land_started ` + batch[1] + `, delivered through \d+$`)
		r.f.waitFor(5*time.Second, func() bool { return len(r.traceLines("connectors/"+m+".trace", started)) > 0 }, c.stop+": land_started "+batch[1]+" in the connector trace")
		lines := r.traceLines("connectors/"+m+".trace", started)
		if d := traceTime(t, lines[0]).Sub(got[0].Done); d > time.Second {
			t.Errorf("COPILOTTAKE_PRODUCT_FAILURE: %s: land_started came %s after the result, want within 1 s", c.stop, d)
		}
		r.waitSeen(msg, m, 30*time.Second)
		r.waitSub(m, "running", "idle", 30*time.Second)
	}
}

// A-2 (B-1): an update first, then end_turn: exactly one land_started on each
// side for the landing.
func TestCopilottakeA2UpdateThenEndOnce(t *testing.T) {
	r, m, id := newCopilotFakeRoom(t, "ct-a2")
	msg := r.post(m, "(CT-UPDATE-END) Do nothing.")
	got := r.waitPrompt(id, "(CT-UPDATE-END)", true, 120*time.Second)
	if len(got) != 1 || got[0].Stop != "end_turn" {
		t.Fatalf("COPILOTTAKE_SETUP_FAILURE: %+v", got)
	}
	batch := ctBatchRE.FindStringSubmatch(got[0].Text)[1]
	r.waitSeen(msg, m, 30*time.Second)
	r.waitSub(m, "running", "idle", 30*time.Second)
	time.Sleep(3 * time.Second) // a second, wrong land_started would have come by now
	if n := len(r.traceLines("connectors/"+m+".trace", regexp.MustCompile(` land_started `+batch+`,`))); n != 1 {
		t.Errorf("COPILOTTAKE_PRODUCT_FAILURE: %d connector land_started rows for %s, want exactly 1", n, batch)
	}
	if n := len(r.traceLines("plugins/teamup.session-manager.trace", regexp.MustCompile(m+` turn started for `+batch+`$`))); n != 1 {
		t.Errorf("COPILOTTAKE_PRODUCT_FAILURE: %d host 'turn started' rows for %s, want exactly 1", n, batch)
	}
}

// A-3 (B-2): the prompt returns an error, and, in a separate run, the process
// exits mid-request. Either way the landing is dropped (land_dropped in the
// trace), the batch lands again when the worker is idle, and the message is
// never Seen before that second landing.
func TestCopilottakeA3ErrorDropsAndRelands(t *testing.T)       { copilottakeA3(t, "(CT-ERROR-ONCE)") }
func TestCopilottakeA3ProcessExitDropsAndRelands(t *testing.T) { copilottakeA3(t, "(CT-EXIT-ONCE)") }

func copilottakeA3(t *testing.T, marker string) {
	r, m, id := newCopilotFakeRoom(t, "ct-a3")
	msg := r.post(m, marker+" Do nothing.")
	r.f.waitFor(120*time.Second, func() bool { return len(r.promptWith(id, marker)) >= 2 }, "the host landing "+marker+" twice (first dropped, then again)")
	r.waitSeen(msg, m, 60*time.Second)
	r.waitSub(m, "running", "idle", 60*time.Second)
	prompts := r.promptWith(id, marker)
	first, second := prompts[0], prompts[1]
	batch := ctBatchRE.FindStringSubmatch(first.Text)[1]
	if marker == "(CT-ERROR-ONCE)" && (!first.Response || first.Stop != "") {
		t.Errorf("COPILOTTAKE_SETUP_FAILURE: the first prompt should have ended in an error: %+v", first)
	}
	if marker == "(CT-EXIT-ONCE)" && (first.Response || first.PID == second.PID) {
		t.Errorf("COPILOTTAKE_SETUP_FAILURE: the first prompt should have lost its process: %+v then %+v", first, second)
	}
	if n := len(r.traceLines("connectors/"+m+".trace", regexp.MustCompile(` land_dropped `+batch+`[:,]`))) + len(r.traceLines("plugins/teamup.session-manager.trace", regexp.MustCompile(m+` land_dropped `+batch+`[:,]`))); n == 0 {
		t.Errorf("COPILOTTAKE_PRODUCT_FAILURE: no land_dropped for %s in either trace", batch)
	}
	seen := r.seenAt(msg, m)
	if !seen.After(second.Sent) {
		t.Errorf("COPILOTTAKE_PRODUCT_FAILURE: the message was Seen at %s, not after the second landing was sent at %s", seen.Format(time.RFC3339Nano), second.Sent.Format(time.RFC3339Nano))
	}
}
