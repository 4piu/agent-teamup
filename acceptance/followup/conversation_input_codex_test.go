//go:build acceptance && managedagents

package followup

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Typing into a managed Codex conversation through the real session manager
// host, with the model-free fake app (the conformance fixture behind its
// socket wrapper). The wrapper keeps the thread's daybreak setting and records
// the app-server requests the host makes.
//
// Run: FU_BINARY=<core> FU_EXPECTED_SHA256=<sha> FU_SCRATCH=/tmp/tf \
//   go test -tags 'acceptance managedagents' -count=1 -timeout 20m -run '^TestConversationInputManagedCodex' -v ./acceptance/followup

func (r *codexRoom) ciSend(t *testing.T, key, member, text string) apiResult {
	t.Helper()
	got := ciCall(r.f, r.owner, http.MethodPost, ciSendPath(member), key, map[string]any{"text": text})
	if got.err != nil {
		t.Fatalf("send %q: %v", text, got.err)
	}
	return got.res
}

func ciDecodeSend(t *testing.T, res apiResult) (outcome string, reply *string) {
	t.Helper()
	var got struct {
		Outcome string  `json:"outcome"`
		Reply   *string `json:"reply"`
	}
	res.decode(t, &got)
	return got.Outcome, got.Reply
}

// appCalls are the app-server requests the wrapper recorded, by method.
func (r *codexRoom) appCalls(method string) []json.RawMessage {
	r.f.t.Helper()
	raw, _ := os.ReadFile(filepath.Join(r.wrapper, "app-calls.jsonl"))
	var out []json.RawMessage
	for _, line := range strings.Split(string(raw), "\n") {
		var call struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal([]byte(line), &call) == nil && call.Method == method {
			out = append(out, call.Params)
		}
	}
	return out
}

// turnStarts counts the turn/start requests whose text contains the text.
func (r *codexRoom) turnStarts(contains string) int {
	r.f.t.Helper()
	raw, _ := os.ReadFile(filepath.Join(r.wrapper, "frames.jsonl"))
	n := 0
	for _, line := range strings.Split(string(raw), "\n") {
		var row struct {
			Dir   string `json:"dir"`
			Frame string `json:"frame"`
		}
		if json.Unmarshal([]byte(line), &row) == nil && row.Dir == "host>fixture" && strings.Contains(row.Frame, `"turn/start"`) && strings.Contains(row.Frame, contains) {
			n++
		}
	}
	return n
}

func TestConversationInputManagedCodex(t *testing.T) {
	// The setup turn, one idle send, then a turn that stays open.
	r := newTFRoom(t, []string{"complete", "complete", "durable_working", "complete", "complete", "complete"}, false)
	m := r.createCodex("typed-codex", "auto")
	_, _, doc := r.worker(m)
	var model, effort string
	_ = json.Unmarshal(doc["model"], &model)
	_ = json.Unmarshal(doc["effort"], &effort)
	status := func(daybreak, state string) string {
		return fmt.Sprintf("Model %s · effort %s · Daybreak %s · %s", model, effort, daybreak, state)
	}
	done := func(what, key, text, want string) {
		t.Helper()
		res := r.ciSend(t, key, m, text)
		outcome, reply := ciDecodeSend(t, res)
		if res.Status != http.StatusOK || outcome != "done" || reply == nil || *reply != want {
			t.Errorf("%s: want 200 done %q, got %d %s", what, want, res.Status, res.Body)
		}
	}
	refused := func(what, key, text, want string) {
		t.Helper()
		ciRefusal(t, what, r.ciSend(t, key, m, text), http.StatusUnprocessableEntity, "worker_refused", want)
	}

	// The list is Teamup's fixed five, with whether each starts a turn.
	res := ciCall(r.f, r.owner, http.MethodGet, ciCommandsPath(m), "", nil)
	if res.err != nil {
		t.Fatal(res.err)
	}
	var list struct {
		Commands []struct {
			Name string `json:"name"`
			Turn *bool  `json:"turn"`
		} `json:"commands"`
	}
	res.res.decode(t, &list)
	var got []string
	for _, c := range list.Commands {
		turn := "null"
		if c.Turn != nil {
			turn = fmt.Sprint(*c.Turn)
		}
		got = append(got, c.Name+":"+turn)
	}
	if want := "status:false,model:false,compact:true,review:true,daybreak:false"; res.res.Status != http.StatusOK || strings.Join(got, ",") != want {
		t.Fatalf("Codex's commands: want %s, got %d %s", want, res.res.Status, res.res.Body)
	}

	// Plain text to an idle worker is one turn.
	if res := r.ciSend(t, "codex-plain-1", m, "typed hello"); res.Status != http.StatusOK || !ciJSONEqual(string(res.Body), `{"outcome":"sent","reply":null}`) {
		t.Fatalf("plain text answers sent: %d %s", res.Status, res.Body)
	}
	r.f.waitFor(30*time.Second, func() bool { return r.turnStarts("typed hello") == 1 }, "the app to take the typed text as a turn")
	r.ciSend(t, "codex-plain-1", m, "typed hello")
	r.waitIdle(m, 60*time.Second)
	if n := r.turnStarts("typed hello"); n != 1 {
		t.Errorf("one key starts one turn, the app saw %d", n)
	}

	// Commands answered at once: status and daybreak.
	done("status before daybreak is set", "codex-status-1", "/status", status("off", "idle"))
	done("daybreak on", "codex-daybreak-on", "/daybreak on", "Daybreak is on.")
	done("status after daybreak on", "codex-status-2", "/status", status("on", "idle"))
	done("daybreak off", "codex-daybreak-off", "/daybreak off", "Daybreak is off.")
	done("status after daybreak off", "codex-status-3", "/status", status("off", "idle"))
	var updates []string
	for _, params := range r.appCalls("thread/metadata/update") {
		var p struct {
			DaybreakEnabled *bool `json:"daybreakEnabled"`
		}
		_ = json.Unmarshal(params, &p)
		if p.DaybreakEnabled != nil {
			updates = append(updates, fmt.Sprint(*p.DaybreakEnabled))
		}
	}
	if strings.Join(updates, ",") != "true,false" {
		t.Errorf("the app was asked to set daybreak true, then false: %v", updates)
	}

	// Refusals carry the room's texts.
	refused("a command Codex doesn't run from here", "codex-diff-1", "/diff", "Codex doesn't run /diff from here.")
	refused("daybreak with another argument", "codex-daybreak-bad", "/daybreak maybe", "Use /daybreak on or /daybreak off.")

	// Commands that start work.
	if res := r.ciSend(t, "codex-compact-1", m, "/compact"); res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"sent"`) {
		t.Errorf("/compact answers sent: %d %s", res.Status, res.Body)
	}
	if n := len(r.appCalls("thread/compact/start")); n != 1 {
		t.Errorf("/compact asks the app to compact once, asked %d times", n)
	}
	r.f.waitFor(30*time.Second, func() bool { return len(r.appCalls("synthetic/turn_completed")) == 1 }, "the compaction turn to end")
	r.waitIdle(m, 30*time.Second)
	if res := r.ciSend(t, "codex-review-1", m, "/review"); res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"sent"`) {
		t.Errorf("/review answers sent: %d %s", res.Status, res.Body)
	}
	if calls := r.appCalls("review/start"); len(calls) != 1 || !strings.Contains(string(calls[0]), `"uncommittedChanges"`) || !strings.Contains(string(calls[0]), `"inline"`) {
		t.Errorf("/review starts an inline review of the uncommitted changes: %s", calls)
	}
	r.f.waitFor(30*time.Second, func() bool { return len(r.appCalls("synthetic/turn_completed")) == 2 }, "the review turn to end")
	r.waitIdle(m, 30*time.Second)

	// A turn is open: text is refused and nothing is written to the app; the
	// commands answered at once still run.
	if res := r.ciSend(t, "codex-long-1", m, "(long turn) keep going"); res.Status != http.StatusOK {
		t.Fatalf("starting a long turn: %d %s", res.Status, res.Body)
	}
	r.f.waitFor(30*time.Second, func() bool { return r.turnStarts("keep going") == 1 }, "the long turn to start")
	before := r.turnStarts("")
	refused("plain text while a turn runs", "codex-busy-1", "typed while busy", "Codex is busy.")
	refused("a turn-starting command while a turn runs", "codex-busy-2", "/compact", "Codex is busy.")
	if after := r.turnStarts(""); after != before {
		t.Errorf("a refused send writes nothing to the app: %d turn starts became %d", before, after)
	}
	done("status while a turn runs", "codex-status-busy", "/daybreak on", "Daybreak is on.")
	if res := r.ciSend(t, "codex-status-4", m, "/status"); res.Status != http.StatusOK || !strings.Contains(string(res.Body), "Daybreak on") {
		t.Errorf("/status runs while a turn runs and shows daybreak on: %d %s", res.Status, res.Body)
	}
}
