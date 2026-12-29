//go:build acceptance && (workerhost || managedagents)

package followup

import (
	"encoding/json"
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

// realInputRound is the app-independent part of a real round trip: list the
// worker's commands, send one plain message, send one listed command, and record
// each answer with its time. wantDone says the command is local to the app and
// answers done with text; otherwise it answers sent and starts a turn.
func realInputRound(t *testing.T, f *fixture, owner, member, app, command string, wantDone bool, idle func(time.Duration), record map[string]any) {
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
	begin := time.Now()
	plain := ciCall(f, owner, http.MethodPost, ciSendPath(member), "real-"+app+"-plain", map[string]any{"text": "Reply with the single word OK and nothing else."})
	if plain.err != nil || plain.res.Status != http.StatusOK || !ciJSONEqual(string(plain.res.Body), `{"outcome":"sent","reply":null}`) {
		t.Fatalf("plain text answers sent: %v %d %s", plain.err, plain.res.Status, plain.res.Body)
	}
	record["plain"] = map[string]any{"status": plain.res.Status, "body": string(plain.res.Body), "answer_ms": time.Since(begin).Milliseconds()}
	idle(240 * time.Second)
	record["plain_turn_ms"] = time.Since(begin).Milliseconds()
	begin = time.Now()
	cmd := ciCall(f, owner, http.MethodPost, ciSendPath(member), "real-"+app+"-command", map[string]any{"text": "/" + command})
	if cmd.err != nil || cmd.res.Status != http.StatusOK {
		t.Fatalf("/%s: %v %d %s", command, cmd.err, cmd.res.Status, cmd.res.Body)
	}
	var out struct {
		Outcome string  `json:"outcome"`
		Reply   *string `json:"reply"`
	}
	cmd.res.decode(t, &out)
	record["command"] = map[string]any{"name": command, "outcome": out.Outcome, "reply": out.Reply, "answer_ms": time.Since(begin).Milliseconds()}
	t.Logf("/%s answers %s after %s: %v", command, out.Outcome, time.Since(begin), out.Reply)
	if wantDone && (out.Outcome != "done" || out.Reply == nil || strings.TrimSpace(*out.Reply) == "") {
		t.Errorf("a local command answers done with its text: %s", cmd.res.Body)
	}
	if !wantDone && out.Outcome != "sent" && out.Outcome != "done" {
		t.Errorf("a listed command answers sent or done: %s", cmd.res.Body)
	}
	idle(240 * time.Second)
	record["command_turn_ms"] = time.Since(begin).Milliseconds()
	realInputEvidence(t, app, record)
}
