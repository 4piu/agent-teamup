//go:build acceptance && workerhost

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

// The real Antigravity round trip of the typed-input route; see
// TestConversationInputRealCopilot for what it records and why it is gated.
// The worker's native conversation is deleted through the worker's own remove
// command when the case ends.
//
// Run: FU_REAL_INPUT=antigravity FU_EVIDENCE=<dir> FU_BINARY=<core> FU_EXPECTED_SHA256=<sha> FU_SCRATCH=/tmp/tf \
//   go test -tags 'acceptance workerhost' -count=1 -timeout 30m -run '^TestConversationInputRealAntigravity' -v ./acceptance/followup

func TestConversationInputRealAntigravity(t *testing.T) {
	if os.Getenv("FU_REAL_INPUT") != "antigravity" {
		t.Skip("FU_REAL_INPUT=antigravity runs this case against the real app")
	}
	const agy = "/home/foo/.local/bin/agy"
	if _, err := os.Stat(agy); err != nil {
		t.Fatalf("fixture precondition: the owner's installed agy: %v", err)
	}
	f := newFixture(t)
	// The fixture gives the room empty HOME/XDG roots; the app must see the owner's sign-in.
	var env []string
	for _, kv := range f.env {
		if !strings.HasPrefix(kv, "HOME=") && !strings.HasPrefix(kv, "XDG_") {
			env = append(env, kv)
		}
	}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "XDG_") {
			env = append(env, kv)
		}
	}
	f.env = env
	f.installSessionManager()
	// The recorder copies the app's ACP stream unchanged into a file beside it: the
	// app's own record of each prompt and of how its turn ended.
	wrap := filepath.Join(f.root, "agywrap")
	if err := os.MkdirAll(wrap, 0o700); err != nil {
		t.Fatal(err)
	}
	f.goBuildTagged(".", filepath.Join(wrap, "agy"), "./acceptance/followup/copilot-acp-tee", "acceptance")
	tee := filepath.Join(wrap, "acp.jsonl")
	for name, value := range map[string]string{"tee.real": agy, "tee.log": tee} {
		if err := os.WriteFile(filepath.Join(wrap, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	section, _ := json.Marshal(map[string]any{"antigravity_binary": filepath.Join(wrap, "agy"), "claude_binary": "/bin/false", "codex_binary": "/bin/false", "copilot_binary": "/bin/false", "opencode_binary": "/bin/false"})
	f.writeCfg(sessionManagerSettings, string(section))
	f.writeCfg("templates.json", `{"antigravity":{"adapter":"antigravity-acp","sandbox":"danger-full-access"}}`)
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	owner := f.operator()
	h := &managedRealHost{f: f, owner: owner}
	model := ""
	f.waitFor(45*time.Second, func() bool {
		var d struct {
			Hosts []struct {
				ID     string `json:"host_id"`
				Report struct {
					Adapters []struct {
						Adapter   string `json:"adapter"`
						Available bool   `json:"available"`
						Models    []struct {
							Model string `json:"model"`
						} `json:"models"`
					} `json:"adapters"`
				} `json:"report"`
			} `json:"hosts"`
		}
		f.do(http.MethodGet, "/v1/hosts", owner, nil).decode(t, &d)
		for _, host := range d.Hosts {
			for _, a := range host.Report.Adapters {
				if a.Adapter == "antigravity-acp" && a.Available {
					h.hostID = host.ID
					// The cheapest listed model: a Flash one when offered.
					for _, m := range a.Models {
						if model == "" || (strings.Contains(m.Model, "flash") && !strings.Contains(model, "flash")) {
							model = m.Model
						}
					}
					return true
				}
			}
		}
		return false
	}, "the host offering the Antigravity adapter")
	r := f.do(http.MethodPost, "/v1/workers", owner, map[string]any{"kind": "create", "idempotency_key": "antigravity-real-input-create", "args": map[string]any{"host": h.hostID, "template": "antigravity", "folder": f.project, "model": model, "effort": nil, "autocompact": "auto", "display_name": "real input antigravity", "description": "owned scratch worker"}})
	if r.Status != http.StatusCreated {
		t.Fatalf("create: %d %s", r.Status, r.Body)
	}
	var c managedCreated
	r.decode(t, &c)
	t.Cleanup(func() {
		rm := f.do(http.MethodPost, "/v1/workers/"+c.MemberID+"/commands", owner, map[string]any{"kind": "remove", "args": map[string]any{"conversation": "delete"}, "idempotency_key": fmt.Sprintf("antigravity-real-input-remove-%d", time.Now().UnixNano())})
		if rm.Status != http.StatusCreated && rm.Status != http.StatusAccepted {
			t.Errorf("cleanup: removing the worker's conversation: %d %s", rm.Status, rm.Body)
			return
		}
		var d managedCommand
		rm.decode(t, &d)
		if got := h.waitCommand(c.MemberID, d.CommandID, 150*time.Second); got.State != "done" {
			t.Errorf("cleanup: the remove command ends %s", got.State)
		}
	})
	if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 150*time.Second); cmd.State != "done" {
		text := ""
		if cmd.ResultText != nil {
			text = *cmd.ResultText
		}
		t.Fatalf("the create ends done: %s %q", cmd.State, text)
	}
	idle := func(d time.Duration) {
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			if _, sub, _ := h.workerStates(c.MemberID); sub != "idle" {
				break
			}
		}
		f.waitFor(d, func() bool { s, sub, _ := h.workerStates(c.MemberID); return s == "running" && sub == "idle" }, "the worker idle")
	}
	idle(120 * time.Second)
	t.Logf("fixture chooses the listed Antigravity model %q", model)
	record := map[string]any{"app": "antigravity", "model": model}
	session := func() string {
		for _, p := range realACPPrompts(tee) {
			return p.Session
		}
		return ""
	}
	realInputRound(t, f, owner, c.MemberID, "antigravity", "usage", "done", acpNative(t, f, tee, session), idle, record)
}
