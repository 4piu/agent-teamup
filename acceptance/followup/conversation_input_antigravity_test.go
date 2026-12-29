//go:build acceptance && workerhost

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

// Typing into a managed Antigravity conversation through the real session
// manager host, with the model-free ACP fake (acceptance/antigravity/fake-agy.py)
// in place of the app. The fake answers a local command only as streamed chunks
// before the prompt ends, as the recorded app does, and keeps an
// ANTIGRAVITY_HOLD turn open until a release file appears.
//
// Run: go test -tags 'acceptance workerhost' -count=1 -timeout 30m -run '^TestConversationInputManagedAntigravity' -v ./acceptance/followup

func agyPrompts(t *testing.T, dir string) []string {
	t.Helper()
	raw, _ := os.ReadFile(filepath.Join(dir, "fake-events.jsonl"))
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var event struct {
			Event string `json:"event"`
			Text  string `json:"text"`
		}
		if json.Unmarshal([]byte(line), &event) == nil && event.Event == "prompt_started" {
			out = append(out, event.Text)
		}
	}
	return out
}

func agyCount(t *testing.T, dir, contains string) int {
	n := 0
	for _, text := range agyPrompts(t, dir) {
		if strings.Contains(text, contains) {
			n++
		}
	}
	return n
}

func TestConversationInputManagedAntigravity(t *testing.T) {
	f := newFixture(t)
	fakeDir := filepath.Join(f.root, "fake-agy")
	if err := os.MkdirAll(fakeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(f.repoRoot(), "acceptance/antigravity/fake-agy.py"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeDir, "agy"), raw, 0o700); err != nil {
		t.Fatal(err)
	}
	f.installSessionManager()
	section, _ := json.Marshal(map[string]any{"antigravity_binary": filepath.Join(fakeDir, "agy"), "claude_binary": "/bin/false", "codex_binary": "/bin/false", "copilot_binary": "/bin/false", "opencode_binary": "/bin/false"})
	f.writeCfg(sessionManagerSettings, string(section))
	templates, _ := json.Marshal(map[string]any{"antigravity": map[string]any{"adapter": "antigravity-acp", "sandbox": "danger-full-access", "model": "gemini-3.8-flash-low"}})
	f.writeCfg("templates.json", string(templates))
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	owner := f.operator()
	var hosts struct {
		Hosts []struct {
			HostID string `json:"host_id"`
			Report struct {
				Adapters []struct {
					Adapter   string `json:"adapter"`
					Available bool   `json:"available"`
				} `json:"adapters"`
			} `json:"report"`
		} `json:"hosts"`
	}
	host := ""
	f.waitFor(30*time.Second, func() bool {
		f.do(http.MethodGet, "/v1/hosts", owner, nil).decode(t, &hosts)
		for _, h := range hosts.Hosts {
			for _, a := range h.Report.Adapters {
				if a.Adapter == "antigravity-acp" && a.Available {
					host = h.HostID
					return true
				}
			}
		}
		return false
	}, "the managed Antigravity adapter offered")
	h := &managedRealHost{f: f, owner: owner, hostID: host}
	created := h.createAgy(t, "typed-antigravity")
	m := created.MemberID
	idle := func() bool {
		w := h.worker(m)
		return w != nil && w.State == "running" && f.workerSub(owner, m) == "idle"
	}
	f.waitFor(30*time.Second, idle, "Antigravity running idle")
	send := func(key, text string) (apiResult, time.Duration) {
		t.Helper()
		begin := time.Now()
		got := ciCall(f, owner, http.MethodPost, ciSendPath(m), key, map[string]any{"text": text})
		if got.err != nil {
			t.Fatalf("send %q: %v", text, got.err)
		}
		return got.res, time.Since(begin)
	}

	// The list is the app's latest available_commands_update, with each hint.
	res := ciCall(f, owner, http.MethodGet, ciCommandsPath(m), "", nil)
	if res.err != nil {
		t.Fatal(res.err)
	}
	var list struct {
		Commands []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Hint        string `json:"hint"`
			Turn        *bool  `json:"turn"`
		} `json:"commands"`
	}
	res.res.decode(t, &list)
	var got []string
	for _, c := range list.Commands {
		got = append(got, c.Name+"|"+c.Description+"|"+c.Hint)
		if c.Turn != nil {
			t.Errorf("Antigravity gives no turn flag for /%s: %v", c.Name, *c.Turn)
		}
	}
	want := "usage|Show session usage|,model|Switch the model|<model>,slow|A local command that takes a while|"
	if res.res.Status != http.StatusOK || strings.Join(got, ",") != want {
		t.Fatalf("Antigravity's commands in its order: want %s, got %d %s", want, res.res.Status, res.res.Body)
	}

	// A local command answers done with its streamed text, joined in order, once per key.
	usage, took := send("agy-usage-1", "/usage")
	var done struct {
		Outcome string  `json:"outcome"`
		Reply   *string `json:"reply"`
	}
	usage.decode(t, &done)
	if usage.Status != http.StatusOK || done.Outcome != "done" || done.Reply == nil || *done.Reply != "### Session\n- Context: 0 / 1048576 tokens (0%)" || took > 5*time.Second {
		t.Errorf("/usage answers done with the joined chunks within the wait: %d %s after %s", usage.Status, usage.Body, took)
	}
	if again, _ := send("agy-usage-1", "/usage"); string(again.Body) != string(usage.Body) {
		t.Errorf("the replay answers the same body: %s vs %s", again.Body, usage.Body)
	}
	if n := agyCount(t, fakeDir, "/usage"); n != 1 {
		t.Errorf("one key is one prompt, the app saw %d", n)
	}

	f.waitFor(30*time.Second, idle, "Antigravity idle after the local command")
	// A command still running after 5 s answers sent.
	slow, took := send("agy-slow-1", "/slow")
	if slow.Status != http.StatusOK || !strings.Contains(ciCompact(string(slow.Body)), `"outcome":"sent"`) || took < 4*time.Second || took > 9*time.Second {
		t.Errorf("a command still running after 5 s answers sent after about 5 s: %d %s after %s", slow.Status, slow.Body, took)
	}
	f.waitFor(30*time.Second, idle, "Antigravity idle after the slow command")

	// Plain text never waits.
	plain, took := send("agy-plain-1", "typed hello agy")
	if plain.Status != http.StatusOK || ciCompact(string(plain.Body)) != `{"outcome":"sent","reply":null}` || took > 4*time.Second {
		t.Fatalf("plain text answers sent at once: %d %s after %s", plain.Status, plain.Body, took)
	}
	f.waitFor(30*time.Second, func() bool { return agyCount(t, fakeDir, "typed hello agy") == 1 }, "the app to take the typed text")
	f.waitFor(30*time.Second, idle, "Antigravity idle after the typed text")

	// A turn is open: any send is refused and nothing reaches the app.
	if res, _ := send("agy-hold-1", "ANTIGRAVITY_HOLD keep going"); res.Status != http.StatusOK {
		t.Fatalf("starting a long turn: %d %s", res.Status, res.Body)
	}
	f.waitFor(30*time.Second, func() bool { return agyCount(t, fakeDir, "ANTIGRAVITY_HOLD") == 1 }, "the long turn to start")
	before := len(agyPrompts(t, fakeDir))
	busyText, _ := send("agy-busy-1", "typed while busy")
	ciRefusal(t, "text while a turn runs", busyText, http.StatusUnprocessableEntity, "worker_refused", "Antigravity is busy.")
	busyCommand, _ := send("agy-busy-2", "/usage")
	ciRefusal(t, "a command while a turn runs", busyCommand, http.StatusUnprocessableEntity, "worker_refused", "Antigravity is busy.")
	if after := len(agyPrompts(t, fakeDir)); after != before {
		t.Errorf("a refused send writes nothing to the app: %d prompts became %d", before, after)
	}
	if err := os.WriteFile(filepath.Join(fakeDir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.waitFor(30*time.Second, idle, "Antigravity idle after the release")
}

func (h *managedRealHost) createAgy(t *testing.T, name string) managedCreated {
	t.Helper()
	res := h.f.do(http.MethodPost, "/v1/workers", h.owner, map[string]any{"kind": "create", "idempotency_key": "agy-create-" + name, "args": map[string]any{
		"host": h.hostID, "template": "antigravity", "folder": h.f.project, "model": "gemini-3.8-flash-low", "effort": nil, "autocompact": "auto",
		"display_name": name, "description": ""}})
	if res.Status != http.StatusCreated {
		t.Fatalf("create %s = %d %s", name, res.Status, res.Body)
	}
	var c managedCreated
	res.decode(t, &c)
	if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 60*time.Second); cmd.State != "done" {
		t.Fatalf("create %s ends done: %+v", name, cmd)
	}
	return c
}

// workerSub is the worker's reported sub-state.
func (f *fixture) workerSub(owner, member string) string {
	var doc struct {
		Worker *struct {
			SubState string `json:"sub_state"`
		} `json:"worker"`
	}
	f.do(http.MethodGet, "/v1/members/"+member, owner, nil).decode(f.t, &doc)
	if doc.Worker == nil {
		return ""
	}
	return doc.Worker.SubState
}
