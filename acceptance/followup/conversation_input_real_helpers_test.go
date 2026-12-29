//go:build acceptance && (workerhost || managedagents)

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

func realInputOnly(t *testing.T, app string) {
	t.Helper()
	if os.Getenv("FU_REAL_INPUT") != app {
		t.Skipf("FU_REAL_INPUT=%s runs this case against the real app", app)
	}
}

// realInputEvidence writes one app's record of the run beside the others.
func realInputEvidence(t *testing.T, app string, record map[string]any) {
	t.Helper()
	dir := os.Getenv("FU_EVIDENCE")
	if dir == "" {
		return
	}
	raw, _ := json.MarshalIndent(record, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "real-input-"+app+".json"), raw, 0o600); err != nil {
		t.Errorf("evidence: %v", err)
	}
}

// realNative is how a case sees an input reach the app itself, apart from the
// room's answer: each function waits for the app's own record of that input and
// of the end of its turn, fails the case when none appears, and returns what it
// saw. native_end_ms is the app's own time from the input to the end of its turn.
type realNative struct {
	plain   func(text string) map[string]any
	command func(name string, reply *string) map[string]any
}

// realInputRound is the app-independent part of a real round trip: list the
// worker's commands, send one plain message and one listed command, require the
// room's answer and the app's own record of each input, and record both with
// their times. A command answers wantOutcome: done for a local command whose
// text comes back, sent for one that runs as a turn.
func realInputRound(t *testing.T, f *fixture, owner, member, app, command, wantOutcome string, native realNative, idle func(time.Duration), record map[string]any) {
	t.Helper()
	res := ciCall(f, owner, http.MethodGet, ciCommandsPath(member), "", nil)
	if res.err != nil || res.res.Status != http.StatusOK {
		t.Fatalf("commands: %v %d %s", res.err, res.res.Status, res.res.Body)
	}
	var list struct {
		Commands []struct {
			Name string `json:"name"`
		} `json:"commands"`
	}
	res.res.decode(t, &list)
	var names []string
	listed := false
	for _, c := range list.Commands {
		names = append(names, c.Name)
		listed = listed || c.Name == command
	}
	record["commands"] = names
	t.Logf("%s lists %d commands: %s", app, len(names), strings.Join(names, " "))
	if !listed {
		t.Fatalf("/%s is not among the listed commands %v", command, names)
	}

	const text = "Reply with the single word OK and nothing else."
	begin := time.Now()
	plain := ciCall(f, owner, http.MethodPost, ciSendPath(member), "real-"+app+"-plain", map[string]any{"text": text})
	if plain.err != nil || plain.res.Status != http.StatusOK || !ciJSONEqual(string(plain.res.Body), `{"outcome":"sent","reply":null}`) {
		t.Fatalf("plain text answers sent: %v %d %s", plain.err, plain.res.Status, plain.res.Body)
	}
	answered := time.Since(begin)
	seen := native.plain(text)
	seen["api_answer_ms"] = answered.Milliseconds()
	record["plain"] = seen
	t.Logf("plain: %v", seen)
	idle(120 * time.Second)

	begin = time.Now()
	cmd := ciCall(f, owner, http.MethodPost, ciSendPath(member), "real-"+app+"-command", map[string]any{"text": "/" + command})
	if cmd.err != nil || cmd.res.Status != http.StatusOK {
		t.Fatalf("/%s: %v %d %s", command, cmd.err, cmd.res.Status, cmd.res.Body)
	}
	answered = time.Since(begin)
	var out struct {
		Outcome string  `json:"outcome"`
		Reply   *string `json:"reply"`
	}
	cmd.res.decode(t, &out)
	if out.Outcome != wantOutcome {
		t.Errorf("/%s answers %s, want %s: %s", command, wantOutcome, wantOutcome, cmd.res.Body)
	}
	if (out.Reply != nil) != (wantOutcome == "done") || (out.Reply != nil && strings.TrimSpace(*out.Reply) == "") {
		t.Errorf("/%s's reply %v fits its outcome %s", command, out.Reply, out.Outcome)
	}
	seen = native.command(command, out.Reply)
	seen["api_answer_ms"] = answered.Milliseconds()
	seen["outcome"] = out.Outcome
	seen["reply"] = out.Reply
	record["command"] = seen
	t.Logf("/%s: %v", command, seen)
	idle(120 * time.Second)
	realInputEvidence(t, app, record)
}

// realPrompt is one session/prompt the host sent to the app and how it ended,
// read from a recording of the app's ACP stream.
type realPrompt struct {
	Session, Text string
	Sent, Done    time.Time
	Stop          string
	Response      bool
}

func realACPPrompts(path string) []realPrompt {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []realPrompt
	index := map[string]int{}
	for _, l := range strings.Split(string(raw), "\n") {
		var rec struct {
			T    string `json:"t"`
			PID  int    `json:"pid"`
			Ev   string `json:"ev"`
			Line string `json:"line"`
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			} `json:"params"`
			Result struct {
				StopReason string `json:"stopReason"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(l), &rec) != nil || (rec.Ev != "to" && rec.Ev != "from") || json.Unmarshal([]byte(rec.Line), &msg) != nil {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, rec.T)
		key := fmt.Sprintf("%d/%s", rec.PID, msg.ID)
		if rec.Ev == "to" && msg.Method == "session/prompt" {
			var text []string
			for _, p := range msg.Params.Prompt {
				text = append(text, p.Text)
			}
			index[key] = len(out)
			out = append(out, realPrompt{Session: msg.Params.SessionID, Text: strings.Join(text, "\n"), Sent: at})
		}
		if rec.Ev == "from" && msg.Method == "" {
			if i, ok := index[key]; ok && !out[i].Response {
				out[i].Done, out[i].Stop, out[i].Response = at, msg.Result.StopReason, true
			}
		}
	}
	return out
}

// acpNative reads the app's own prompts from a recording of its ACP stream:
// the prompt text it was sent, how its turn ended, and the time between.
func acpNative(t *testing.T, f *fixture, tee string, session func() string) realNative {
	see := func(exact string) map[string]any {
		t.Helper()
		var got []realPrompt
		f.waitFor(120*time.Second, func() bool {
			got = nil
			for _, p := range realACPPrompts(tee) {
				if p.Session == session() && strings.TrimSpace(p.Text) == exact {
					got = append(got, p)
				}
			}
			return len(got) > 0 && got[0].Response
		}, "the app's own record of the prompt "+exact+" and the end of its turn")
		if len(got) != 1 || got[0].Stop != "end_turn" {
			t.Fatalf("the app's own record of %q: %+v", exact, got)
		}
		return map[string]any{"native_prompt": got[0].Text, "native_stop": got[0].Stop, "native_end_ms": got[0].Done.Sub(got[0].Sent).Milliseconds()}
	}
	return realNative{
		plain:   func(text string) map[string]any { return see(text) },
		command: func(name string, _ *string) map[string]any { return see("/" + name) },
	}
}
