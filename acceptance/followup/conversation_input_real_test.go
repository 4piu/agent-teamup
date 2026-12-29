//go:build acceptance && managedagents

package followup

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// One real round trip per installed app through the typed-input route, on a
// scratch managed worker, each with the app's cheapest listed model. The case
// lists the worker's commands, sends one plain message and one listed command,
// and records what came back. It spends the app's own included quota, so it runs
// only when FU_REAL_INPUT names the app.
//
// Run: FU_REAL_INPUT=copilot FU_EVIDENCE=<dir> FU_BINARY=<core> FU_EXPECTED_SHA256=<sha> FU_SCRATCH=/tmp/tf \
//   go test -tags 'acceptance managedagents' -count=1 -timeout 30m -run '^TestConversationInputReal' -v ./acceptance/followup

func TestConversationInputRealCopilot(t *testing.T) {
	realInputOnly(t, "copilot")
	r := newManagedCopilotRoom(t)
	m, id := r.createCP("real-input-copilot")
	record := map[string]any{"app": "copilot", "session": id}
	// Copilot's local /session answers from the app inside one turn.
	realInputRound(t, r.f, r.owner, m, "copilot", "session", "done", acpNative(t, r.f, r.teeLog, func() string { return id }), func(d time.Duration) { r.waitIdle(m, d) }, record)
}

func TestConversationInputRealCodex(t *testing.T) {
	realInputOnly(t, "codex")
	r := newManagedCodexRoom(t)
	m := r.createCodex("real-input-codex", "auto")
	thread := r.thread(m)
	record := map[string]any{"app": "codex", "thread": thread}
	// Codex's own record is the thread's rollout: one more user input line per typed text.
	native := realNative{
		plain: func(text string) map[string]any {
			var n int
			r.f.waitFor(120*time.Second, func() bool { n = countLines(r.rollout(thread), text); return n == 1 }, "the thread's rollout to hold the typed text once")
			return map[string]any{"native_rollout_lines": n}
		},
		command: func(name string) map[string]any {
			return map[string]any{"native_rollout_lines": len(r.rollout(thread))}
		},
	}
	realInputRound(t, r.f, r.owner, m, "codex", "status", "done", native, r.turnEnd(m), record)
}

func TestConversationInputRealOpenCode(t *testing.T) {
	realInputOnly(t, "opencode")
	r := newManagedOpenCodeRoom(t)
	m, ses := r.createOC("real-input-opencode")
	record := map[string]any{"app": "opencode", "session": ses}
	// OpenCode's own record is its message list for this session, read from the app.
	server := r.mustWorkerServer(ses)
	messages := func() []any {
		code, body := server.do(http.MethodGet, "/api/session/"+ses+"/message", nil)
		if code != http.StatusOK {
			t.Fatalf("the app's messages = %d %s", code, body)
		}
		data, _ := jsonGet(body, "data").([]any)
		return data
	}
	type nativeRecord struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Outcome string `json:"outcome"`
		Time    struct {
			Created int64 `json:"created"`
		} `json:"time"`
	}
	read := func() (users, idles []nativeRecord) {
		var all []nativeRecord
		_ = json.Unmarshal([]byte(mustJSON(messages())), &all)
		for _, rec := range all {
			switch {
			case rec.Type == "user":
				users = append(users, rec)
			case rec.Type == "idle" && rec.Outcome == "succeeded":
				idles = append(idles, rec)
			}
		}
		return
	}
	lastIdle := func(idles []nativeRecord) int64 {
		var at int64
		for _, rec := range idles {
			if rec.Time.Created > at {
				at = rec.Time.Created
			}
		}
		return at
	}
	native := realNative{
		// A plain message is one user message holding exactly the typed text, and its turn ends.
		plain: func(text string) map[string]any {
			var users, idles []nativeRecord
			r.f.waitFor(120*time.Second, func() bool { users, idles = read(); return len(users) == 1 && len(idles) == 1 }, "the app's record of the typed text and the end of its turn")
			if users[0].Text != text {
				t.Fatalf("the app's user message is exactly the typed text: %q", users[0].Text)
			}
			return map[string]any{"native_user_text": users[0].Text, "native_end_ms": lastIdle(idles) - users[0].Time.Created}
		},
		// A listed command is the app's own expansion of that command, never the typed
		// "/init" as text, and its turn ends.
		command: func(name string) map[string]any {
			var users, idles []nativeRecord
			r.f.waitFor(240*time.Second, func() bool { users, idles = read(); return len(users) == 2 && len(idles) == 2 }, "the app's record of the command and the end of its turn")
			for _, u := range users {
				if strings.TrimSpace(u.Text) == "/"+name {
					t.Fatalf("the command reached the app as plain text: %q", u.Text)
				}
			}
			expanded := users[0]
			for _, u := range users {
				if u.Time.Created > expanded.Time.Created {
					expanded = u
				}
			}
			if !strings.HasPrefix(expanded.Text, "Create or update `AGENTS.md`") {
				t.Fatalf("the app's record of the command is its own expansion: %.80q", expanded.Text)
			}
			return map[string]any{"native_user_text_start": expanded.Text[:60], "native_end_ms": lastIdle(idles) - expanded.Time.Created}
		},
	}
	realInputRound(t, r.f, r.owner, m, "opencode", "init", "sent", native, r.turnEnd(m), record)
}

// turnEnd waits for the worker to read idle, after any turn it started has begun.
func (r *codexRoom) turnEnd(m string) func(time.Duration) {
	return func(d time.Duration) {
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			if s, b, _ := r.worker(m); s != "running" || b != "idle" {
				break
			}
		}
		r.waitIdle(m, d)
	}
}

func mustJSON(v any) string { raw, _ := json.Marshal(v); return string(raw) }
