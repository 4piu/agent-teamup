//go:build acceptance && managedagents

package followup

import (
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

	res := ciCall(r.f, r.owner, http.MethodGet, ciCommandsPath(m), "", nil)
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
	for _, c := range list.Commands {
		names = append(names, c.Name)
	}
	record["commands"] = names
	t.Logf("Copilot lists %d commands: %s", len(names), strings.Join(names, " "))
	if len(names) == 0 {
		t.Fatalf("the real app lists no commands: %s", res.res.Body)
	}

	// A plain message is one prompt and a real turn that ends.
	begin := time.Now()
	plain := ciCall(r.f, r.owner, http.MethodPost, ciSendPath(m), "real-cp-plain", map[string]any{"text": "Reply with the single word OK and nothing else."})
	if plain.err != nil || plain.res.Status != http.StatusOK || !ciJSONEqual(string(plain.res.Body), `{"outcome":"sent","reply":null}`) {
		t.Fatalf("plain text answers sent: %v %d %s", plain.err, plain.res.Status, plain.res.Body)
	}
	record["plain"] = map[string]any{"status": plain.res.Status, "body": string(plain.res.Body), "answer_ms": time.Since(begin).Milliseconds()}
	r.waitPrompt(id, "Reply with the single word OK", true, 120*time.Second)
	r.waitIdle(m, 120*time.Second)
	record["plain_turn_ms"] = time.Since(begin).Milliseconds()

	// A listed local command: the real app's own text comes back, with its time.
	command := ""
	for _, n := range names {
		if n == "session" || n == "usage" {
			command = n
			break
		}
	}
	if command == "" {
		t.Fatalf("neither /session nor /usage is listed: %v", names)
	}
	begin = time.Now()
	cmd := ciCall(r.f, r.owner, http.MethodPost, ciSendPath(m), "real-cp-command", map[string]any{"text": "/" + command})
	if cmd.err != nil || cmd.res.Status != http.StatusOK {
		t.Fatalf("/%s: %v %d %s", command, cmd.err, cmd.res.Status, cmd.res.Body)
	}
	var done struct {
		Outcome string  `json:"outcome"`
		Reply   *string `json:"reply"`
	}
	cmd.res.decode(t, &done)
	record["command"] = map[string]any{"name": command, "outcome": done.Outcome, "reply": done.Reply, "answer_ms": time.Since(begin).Milliseconds()}
	t.Logf("/%s answers %s after %s: %v", command, done.Outcome, time.Since(begin), done.Reply)
	if done.Outcome != "done" || done.Reply == nil || strings.TrimSpace(*done.Reply) == "" {
		t.Errorf("the real local command answers done with its text: %s", cmd.res.Body)
	}
	r.waitIdle(m, 60*time.Second)
	realInputEvidence(t, "copilot", record)
}

func TestConversationInputRealCodex(t *testing.T) {
	realInputOnly(t, "codex")
	r := newManagedCodexRoom(t)
	m := r.createCodex("real-input-codex", "auto")
	record := map[string]any{"app": "codex", "thread": r.thread(m)}
	realInputRound(t, r.f, r.owner, m, "codex", "status", true, r.turnEnd(m), record)
}

func TestConversationInputRealOpenCode(t *testing.T) {
	realInputOnly(t, "opencode")
	r := newManagedOpenCodeRoom(t)
	m, ses := r.createOC("real-input-opencode")
	record := map[string]any{"app": "opencode", "session": ses}
	realInputRound(t, r.f, r.owner, m, "opencode", "init", false, r.turnEnd(m), record)
}

// turnEnd waits for the worker's turn to start, up to 20 s, then to end. A turn
// too short to be seen starting is taken as ended when the worker reads idle.
func (r *codexRoom) turnEnd(m string) func(time.Duration) {
	return func(d time.Duration) {
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			if s, b, _ := r.worker(m); s != "running" || b != "idle" {
				break
			}
		}
		r.waitIdle(m, d)
	}
}
