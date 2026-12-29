//go:build acceptance && managedagents

package followup

import (
	"encoding/json"
	"fmt"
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
	// Codex's own record is the thread's rollout and the app's own thread/read.
	// A plain message is exactly one user message with the typed text, and its turn
	// ends with a task_complete record. /status is a local command: it adds no user
	// message, and its reply is the thread/read fields the app returns.
	type rolloutLine struct {
		Type    string `json:"type"`
		Payload struct {
			Type       string `json:"type"`
			Role       string `json:"role"`
			TurnID     string `json:"turn_id"`
			DurationMS int64  `json:"duration_ms"`
			Content    []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"payload"`
	}
	scan := func() (users []string, userAt, completeAt int, duration int64) {
		userAt, completeAt = -1, -1
		for i, raw := range r.rollout(thread) {
			var l rolloutLine
			if json.Unmarshal([]byte(raw), &l) != nil {
				continue
			}
			switch {
			case l.Type == "response_item" && l.Payload.Type == "message" && l.Payload.Role == "user" && len(l.Payload.Content) > 0:
				text := strings.TrimSpace(l.Payload.Content[0].Text)
				if !strings.HasPrefix(text, "<environment_context>") {
					users = append(users, text)
					userAt = i
				}
			case l.Type == "event_msg" && l.Payload.Type == "task_complete":
				completeAt, duration = i, l.Payload.DurationMS
			}
		}
		return
	}
	onboarding := len(func() []string { u, _, _, _ := scan(); return u }())
	native := realNative{
		plain: func(text string) map[string]any {
			var users []string
			var userAt, completeAt int
			var duration int64
			r.f.waitFor(120*time.Second, func() bool {
				users, userAt, completeAt, duration = scan()
				return len(users) == onboarding+1 && completeAt > userAt
			}, "the thread's rollout to hold the typed text once and the end of its turn")
			if users[len(users)-1] != text {
				t.Fatalf("the thread's newest user message is exactly the typed text: %q", users[len(users)-1])
			}
			return map[string]any{"native_user_text": users[len(users)-1], "native_turn_ms": duration}
		},
		command: func(name string, reply *string) map[string]any {
			users, _, _, _ := scan()
			if len(users) != onboarding+1 {
				t.Fatalf("a local command adds no user message: %d user messages, want %d", len(users), onboarding+1)
			}
			var read struct {
				Thread struct {
					Model           *string `json:"model"`
					ReasoningEffort *string `json:"reasoningEffort"`
					DaybreakEnabled *bool   `json:"daybreakEnabled"`
					Status          struct {
						Type string `json:"type"`
					} `json:"status"`
				} `json:"thread"`
			}
			got := r.native(r.work).call("thread/read", map[string]any{"threadId": thread, "includeTurns": false})
			if err := json.Unmarshal([]byte(got), &read); err != nil || strings.HasPrefix(got, "error:") {
				t.Fatalf("the app's thread/read: %s", got)
			}
			val := func(p *string) string {
				if p == nil {
					return ""
				}
				return *p
			}
			daybreak := "off"
			if read.Thread.DaybreakEnabled != nil && *read.Thread.DaybreakEnabled {
				daybreak = "on"
			}
			// Model, effort and Daybreak are the thread's own. The status is the loaded
			// thread's in the worker's app-server (idle); a second app-server that has
			// not loaded the thread reports it notLoaded, so it is not compared.
			want := fmt.Sprintf("Model %s · effort %s · Daybreak %s · ", val(read.Thread.Model), val(read.Thread.ReasoningEffort), daybreak)
			if reply == nil || *reply != want+"idle" {
				t.Fatalf("the reply is the app's own thread fields, idle: want %q, got %v", want+"idle", func() string {
					if reply == nil {
						return "<nil>"
					}
					return *reply
				}())
			}
			want += "idle (the app's own thread/read says " + read.Thread.Status.Type + " in a second app-server)"
			return map[string]any{"native_thread_read": want}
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
		command: func(name string, _ *string) map[string]any {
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
			return map[string]any{"native_user_text_start": expanded.Text[:min(len(expanded.Text), 60)], "native_end_ms": lastIdle(idles) - expanded.Time.Created}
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
