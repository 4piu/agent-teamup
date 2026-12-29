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
	// The gate relays every frame between the host and the real app-server
	// unchanged and records them: the worker's own native requests and answers.
	codexRoomHook = func(f *fixture, room *codexRoom, section, templates map[string]any) {
		for _, name := range []string{"gate-on", "observe-only"} {
			if err := os.WriteFile(filepath.Join(room.wrapper, name), []byte("1"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	defer func() { codexRoomHook = nil }()
	r := newManagedCodexRoom(t)
	m := r.createCodex("real-input-codex", "auto")
	thread := r.thread(m)
	record := map[string]any{"app": "codex", "thread": thread}

	type frame struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			ThreadID     string `json:"threadId"`
			IncludeTurns *bool  `json:"includeTurns"`
			Input        []struct {
				Text string `json:"text"`
			} `json:"input"`
		} `json:"params"`
		Result struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
			Thread struct {
				Model           *string `json:"model"`
				ReasoningEffort *string `json:"reasoningEffort"`
				DaybreakEnabled *bool   `json:"daybreakEnabled"`
				Status          struct {
					Type string `json:"type"`
				} `json:"status"`
			} `json:"thread"`
		} `json:"result"`
	}
	type recorded struct {
		Event string `json:"event"`
		Frame frame  `json:"frame"`
	}
	frames := func() []recorded {
		raw, _ := os.ReadFile(filepath.Join(r.wrapper, "gate-record.jsonl"))
		var out []recorded
		for _, line := range strings.Split(string(raw), "\n") {
			var rec recorded
			if json.Unmarshal([]byte(line), &rec) == nil && rec.Event != "" {
				out = append(out, rec)
			}
		}
		return out
	}
	// answer is the native answer to the request with this id, after position from.
	answer := func(all []recorded, from int, id json.RawMessage) *frame {
		for _, rec := range all[from:] {
			if rec.Event == "native_response" && rec.Frame.Method == "" && string(rec.Frame.ID) == string(id) {
				f := rec.Frame
				return &f
			}
		}
		return nil
	}
	type taskEnd struct {
		Type    string `json:"type"`
		Payload struct {
			Type       string `json:"type"`
			TurnID     string `json:"turn_id"`
			DurationMS int64  `json:"duration_ms"`
		} `json:"payload"`
	}
	mark := 0
	native := realNative{
		// A plain message is one turn/start on this thread whose input is exactly the typed
		// text; the turn its answer names ends with a task_complete record of that same turn.
		plain: func(text string) map[string]any {
			var turnID string
			var duration int64
			r.f.waitFor(120*time.Second, func() bool {
				all := frames()
				starts := 0
				turnID = ""
				for i, rec := range all {
					f := rec.Frame
					if rec.Event != "native_request" || f.Method != "turn/start" || f.Params.ThreadID != thread || len(f.Params.Input) != 1 || f.Params.Input[0].Text != text {
						continue
					}
					starts++
					if a := answer(all, i, f.ID); a != nil {
						turnID = a.Result.Turn.ID
					}
				}
				if starts > 1 {
					t.Fatalf("the typed text started %d turns on the thread, want 1", starts)
				}
				if starts != 1 || turnID == "" {
					return false
				}
				for _, line := range r.rollout(thread) {
					var e taskEnd
					if json.Unmarshal([]byte(line), &e) == nil && e.Type == "event_msg" && e.Payload.Type == "task_complete" && e.Payload.TurnID == turnID {
						duration = e.Payload.DurationMS
						return true
					}
				}
				return false
			}, "the typed text's turn/start on the thread and its turn's task_complete")
			mark = len(frames())
			return map[string]any{"native_turn_id": turnID, "native_turn_ms": duration}
		},
		// /status is a local command: the worker's own app-server gets one thread/read of
		// this thread with includeTurns false, and its answer's fields are the reply.
		command: func(name string, reply *string) map[string]any {
			var read *frame
			r.f.waitFor(30*time.Second, func() bool {
				all := frames()
				for i := mark; i < len(all); i++ {
					f := all[i].Frame
					if all[i].Event == "native_request" && f.Method == "thread/read" && f.Params.ThreadID == thread && f.Params.IncludeTurns != nil && !*f.Params.IncludeTurns {
						if read = answer(all, i, f.ID); read != nil {
							return true
						}
					}
				}
				return false
			}, "the worker's own thread/read of this thread (includeTurns false) and its answer")
			for _, rec := range frames()[mark:] {
				if rec.Event == "native_request" && rec.Frame.Method == "turn/start" {
					t.Fatalf("a local command starts no turn")
				}
			}
			val := func(p *string) string {
				if p == nil {
					return ""
				}
				return *p
			}
			daybreak := "off"
			if read.Result.Thread.DaybreakEnabled != nil && *read.Result.Thread.DaybreakEnabled {
				daybreak = "on"
			}
			want := fmt.Sprintf("Model %s · effort %s · Daybreak %s · %s", val(read.Result.Thread.Model), val(read.Result.Thread.ReasoningEffort), daybreak, read.Result.Thread.Status.Type)
			if reply == nil || *reply != want {
				got := "<nil>"
				if reply != nil {
					got = *reply
				}
				t.Fatalf("the reply is the worker's own thread/read answer: want %q, got %q", want, got)
			}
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
