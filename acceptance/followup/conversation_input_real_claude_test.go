//go:build acceptance && workerhost

package followup

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The real Claude Code round trip of the typed-input route; see
// TestConversationInputRealCopilot for what it records and why it is gated.
//
// Run: FU_REAL_INPUT=claude FU_EVIDENCE=<dir> FU_BINARY=<core> FU_EXPECTED_SHA256=<sha> FU_SCRATCH=/tmp/tf \
//   go test -tags 'acceptance workerhost' -count=1 -timeout 30m -run '^TestConversationInputRealClaude' -v ./acceptance/followup

func TestConversationInputRealClaude(t *testing.T) {
	if os.Getenv("FU_REAL_INPUT") != "claude" {
		t.Skip("FU_REAL_INPUT=claude runs this case against the real app")
	}
	claude, err := exec.LookPath("claude")
	if err != nil {
		t.Fatalf("fixture precondition: the owner's installed claude: %v", err)
	}
	f := newFixtureAtMode(t, "project", 0o700)
	// The fixture gives the room empty HOME/XDG roots; Claude Code must see the owner's sign-in.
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
	section, _ := json.Marshal(map[string]any{"claude_binary": claude})
	f.writeCfg(sessionManagerSettings, string(section))
	tpl, _ := json.Marshal(map[string]any{"claude-worker": map[string]any{"adapter": "claude-stream-json", "model": "haiku", "reasoning_effort": "low"}})
	f.writeCfg("templates.json", string(tpl))
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	h := &managedRealHost{f: f, owner: f.operator()}
	var hosts struct {
		Hosts []struct {
			HostID string          `json:"host_id"`
			Report json.RawMessage `json:"report"`
		} `json:"hosts"`
	}
	f.waitFor(30*time.Second, func() bool {
		res := f.do(http.MethodGet, "/v1/hosts", h.owner, nil)
		return res.Status == http.StatusOK && json.Unmarshal(res.Body, &hosts) == nil && len(hosts.Hosts) == 1 && string(hosts.Hosts[0].Report) != "null"
	}, "the session-manager host listed with its capability report")
	h.hostID = hosts.Hosts[0].HostID
	// Native history this run makes is under the owner's Claude folder for this scratch project only.
	t.Cleanup(func() {
		slug := regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(f.project, "-")
		home, _ := os.UserHomeDir()
		if slug != "" && strings.Contains(slug, "tf") {
			_ = os.RemoveAll(filepath.Join(home, ".claude", "projects", slug))
		}
	})

	c := h.create("real-input-claude", "haiku", "low")
	if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 120*time.Second); cmd.State != "done" {
		t.Fatalf("the create ends done: %+v", cmd)
	}
	h.waitState(c.MemberID, "running", 60*time.Second)
	idle := func(d time.Duration) {
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			if _, sub, _ := h.workerStates(c.MemberID); sub != "idle" {
				break
			}
		}
		f.waitFor(d, func() bool { s, sub, _ := h.workerStates(c.MemberID); return s == "running" && sub == "idle" }, "the worker idle")
	}
	idle(120 * time.Second)
	record := map[string]any{"app": "claude", "model": "haiku"}
	// Claude Code's own record is the conversation it keeps: the typed prompt, then
	// its reply. A local command keeps the prompt and its own output as the reply.
	seen := func(text string, kind string) map[string]any {
		begin := time.Now()
		h.waitItemWithin(t, c.MemberID, "prompt", text, 120*time.Second)
		items := h.waitReplyAfter(t, c.MemberID, text, 120*time.Second)
		return map[string]any{"native_prompt": text, "native_reply": items, "reply_observed_ms": time.Since(begin).Milliseconds(), "kind": kind}
	}
	native := realNative{
		plain:   func(text string) map[string]any { return seen(text, "turn") },
		command: func(name string, _ *string) map[string]any { return seen("/"+name, "local") },
	}
	realInputRound(t, f, h.owner, c.MemberID, "claude", "usage", "sent", native, idle, record)
}

// waitItemWithin waits for a history item of the kind reading exactly text.
func (h *managedRealHost) waitItemWithin(t *testing.T, member, kind, text string, within time.Duration) {
	t.Helper()
	h.f.waitFor(within, func() bool {
		for _, item := range h.conversationItems(t, member) {
			if item.Kind == kind && strings.TrimSpace(item.Text) == text {
				return true
			}
		}
		return false
	}, "a "+kind+" item reading "+text)
}

// waitReplyAfter waits for a non-empty reply item after the last prompt reading text.
func (h *managedRealHost) waitReplyAfter(t *testing.T, member, text string, within time.Duration) string {
	t.Helper()
	var reply string
	h.f.waitFor(within, func() bool {
		after := false
		reply = ""
		for _, item := range h.conversationItems(t, member) {
			switch {
			case item.Kind == "prompt":
				after = strings.TrimSpace(item.Text) == text
			case after && item.Kind == "reply" && strings.TrimSpace(item.Text) != "":
				reply = strings.TrimSpace(item.Text)
			}
		}
		return reply != ""
	}, "a reply after the prompt "+text)
	return reply
}
