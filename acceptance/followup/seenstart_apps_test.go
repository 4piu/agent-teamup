//go:build acceptance && managedagents

package followup

// SEENSTART for the apps other than Claude Code (no held signal; the app's
// cheapest real model, AGENTS §7 standing scratch-model permission). The oracle
// is the app's own native record of taking the message in (its timestamp); the
// room must show Seen no earlier than that.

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

// seenAtFor is when the room recorded member as having Seen the message.
func (r *codexRoom) seenAtFor(id, member string) (time.Time, bool) {
	r.f.t.Helper()
	var shown struct {
		ReadState []struct {
			Member string  `json:"member_id"`
			Seen   *string `json:"seen_at"`
		} `json:"read_state"`
	}
	r.f.do(http.MethodGet, "/v1/messages/"+id, r.owner, nil).decode(r.f.t, &shown)
	for _, rs := range shown.ReadState {
		if rs.Member == member && rs.Seen != nil {
			at, err := time.Parse(time.RFC3339Nano, *rs.Seen)
			if err != nil {
				r.f.t.Fatalf("seen_at %q: %v", *rs.Seen, err)
			}
			return at, true
		}
	}
	return time.Time{}, false
}

// Codex: the rollout's user line for the message carries the time Codex
// Took it into a turn.
func TestSeenstartCodex(t *testing.T) {
	var r *codexRoom
	var thread string
	// registered first, so it runs after the room's own cleanup
	t.Cleanup(func() {
		if thread == "" {
			return
		}
		if files, _ := filepath.Glob(filepath.Join(r.codexHome, "sessions", "*", "*", "*", "rollout-*-"+thread+".jsonl")); len(files) == 0 {
			t.Logf("native thread %s: removed", thread)
		} else {
			t.Logf("native thread %s: still present after cleanup", thread)
		}
	})
	r = newManagedCodexRoom(t)
	model, effort := r.cheapModel()
	m := r.createCodex("seen-on-start-codex", "auto")
	thread = r.thread(m)
	t.Logf("scratch model: codex %s effort %s; native thread created: %s", model, effort, thread)
	sent := r.f.post(r.person, r.channel, m, "(TURN-START-CODEX) Do nothing and end your turn.", nil)
	var seen time.Time
	r.f.waitFor(150*time.Second, func() bool { var ok bool; seen, ok = r.seenAtFor(sent.ID, m); return ok }, "the room shows Seen")
	var took time.Time
	r.f.waitFor(60*time.Second, func() bool {
		for _, line := range r.rolloutNow(thread) {
			if !strings.Contains(line, "TURN-START-CODEX") || !strings.Contains(line, `"role":"user"`) {
				continue
			}
			var rec struct {
				Timestamp string `json:"timestamp"`
			}
			if json.Unmarshal([]byte(line), &rec) == nil {
				if at, err := time.Parse(time.RFC3339Nano, rec.Timestamp); err == nil {
					took = at
					return true
				}
			}
		}
		return false
	}, "the message is in the native rollout as a user message")
	if seen.Truncate(time.Millisecond).Before(took.Truncate(time.Millisecond)) {
		t.Fatalf("SEENSTART_PRODUCT_FAILURE: Seen at %s is earlier than Codex taking the message in at %s", seen.Format(time.RFC3339Nano), took.Format(time.RFC3339Nano))
	}
	if n := countLines(r.rolloutNow(thread), "TURN-START-CODEX"); n < 1 {
		t.Errorf("the message never reached the conversation")
	}
}

// OpenCode: the session's own user message carries the time OpenCode took
// the message in.
func TestSeenstartOpenCode(t *testing.T) {
	r := newManagedOpenCodeRoom(t)
	_, withoutLevels := r.defaultEffortModels()
	m, ses := r.createOCModel("seen-on-start-opencode", withoutLevels)
	t.Logf("scratch model: opencode %s (free route); native session created: %s (removed by the room's session cleanup)", withoutLevels, ses)
	s := r.mustWorkerServer(ses)
	sent := r.f.post(r.person, r.channel, m, "(TURN-START-OPENCODE) Do nothing and end your turn.", nil)
	var seen time.Time
	r.f.waitFor(240*time.Second, func() bool { _ = r.f.heartbeat(r.owner); var ok bool; seen, ok = r.seenAtFor(sent.ID, m); return ok }, "the room shows Seen")
	var took time.Time
	r.f.waitFor(120*time.Second, func() bool {
		for _, msg := range nativeMessages(t, s, ses) {
			if msg["type"] != "user" || !strings.Contains(fmt.Sprint(msg["text"]), "TURN-START-OPENCODE") {
				continue
			}
			t.Logf("native user message: %v", msg)
			if at, ok := ocMessageTime(msg); ok {
				took = at
				return true
			}
		}
		return false
	}, "the message is in the native session as a user message with a time")
	if seen.Truncate(time.Millisecond).Before(took.Truncate(time.Millisecond)) {
		t.Fatalf("SEENSTART_PRODUCT_FAILURE: Seen at %s is earlier than OpenCode taking the message in at %s", seen.Format(time.RFC3339Nano), took.Format(time.RFC3339Nano))
	}
}

// ocMessageTime reads the creation time of a native OpenCode message.
func ocMessageTime(msg map[string]any) (time.Time, bool) {
	for _, key := range []string{"time", "created", "timeCreated"} {
		switch v := msg[key].(type) {
		case float64:
			return time.UnixMilli(int64(v)), true
		case string:
			if at, err := time.Parse(time.RFC3339Nano, v); err == nil {
				return at, true
			}
		case map[string]any:
			if c, ok := v["created"].(float64); ok {
				return time.UnixMilli(int64(c)), true
			}
		}
	}
	return time.Time{}, false
}

// Copilot: the tee records the Agent Client Protocol stream. Copilot takes a
// prompt into a turn with its first session/update after the host's
// Session/prompt; the room must show Seen no earlier.
func TestSeenstartCopilot(t *testing.T) {
	var r *copilotRoom
	var id string
	t.Cleanup(func() {
		if id == "" {
			return
		}
		if _, err := os.Stat(r.stateDir(id)); err != nil {
			t.Logf("native session %s: removed", id)
		} else {
			t.Logf("native session %s: still present after cleanup", id)
		}
	})
	r = newManagedCopilotRoom(t)
	m, sid := r.createCP("seen-on-start-copilot")
	id = sid
	t.Logf("scratch model: copilot auto; native session created: %s", id)
	sent := r.f.post(r.person, r.channel, m, "(TURN-START-COPILOT) Do nothing and end your turn.", nil)
	var prompt copilotPrompt
	r.f.waitFor(240*time.Second, func() bool {
		got := r.promptWith(id, "TURN-START-COPILOT")
		if len(got) == 0 {
			return false
		}
		prompt = got[0]
		return true
	}, "the host sent the prompt")
	var took time.Time
	r.f.waitFor(240*time.Second, func() bool {
		for _, l := range r.records() {
			if l.Ev != "from" || !l.T.After(prompt.Sent) {
				continue
			}
			var msg struct {
				Method string `json:"method"`
				Params struct {
					SessionID string `json:"sessionId"`
				} `json:"params"`
			}
			if json.Unmarshal([]byte(l.Line), &msg) == nil && msg.Method == "session/update" && msg.Params.SessionID == id {
				took = l.T
				return true
			}
		}
		return false
	}, "Copilot's first session/update after the prompt")
	var seen time.Time
	r.f.waitFor(120*time.Second, func() bool { var ok bool; seen, ok = r.seenAtFor(sent.ID, m); return ok }, "the room shows Seen")
	if seen.Truncate(time.Millisecond).Before(took.Truncate(time.Millisecond)) {
		t.Fatalf("SEENSTART_PRODUCT_FAILURE: Seen at %s is earlier than Copilot taking the message in at %s", seen.Format(time.RFC3339Nano), took.Format(time.RFC3339Nano))
	}
	r.waitIdle(m, 120*time.Second)
}
