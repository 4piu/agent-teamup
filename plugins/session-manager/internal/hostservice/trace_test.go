package hostservice

import (
	"errors"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// T-2/T-4 (host half): a landing leaves received, sent and turn-started rows
// with the batch ID, and a refusal and a drop leave theirs.
func TestDeliveryTraceRecordsEachHostHop(t *testing.T) {
	root := t.TempDir()
	tr := newDeliveryTrace(root)
	tr.apps.Store("mem_a", "Codex")
	tr.received("mem_a", "r1", "bat_1")
	tr.handedOver("mem_a", "r1", nil)
	tr.settled("mem_a", "r1", true, "")
	tr.received("mem_a", "r2", "bat_2")
	tr.handedOver("mem_a", "r2", errors.New("Codex is busy"))
	tr.received("mem_a", "r3", "bat_3")
	tr.handedOver("mem_a", "r3", nil)
	tr.settled("mem_a", "r3", false, "Codex needs you.")
	tr.close()
	path := filepath.Join(root, ".teamup", "logs", "plugins", "teamup.session-manager.trace")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0600 {
		t.Fatalf("mode %v", info.Mode())
	}
	var texts []string
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		_, text, _ := strings.Cut(l, " ")
		texts = append(texts, text)
	}
	want := []string{
		"mem_a land bat_1 received", "mem_a prompt bat_1 sent to Codex", "mem_a turn started for bat_1",
		"mem_a land bat_2 received", "mem_a prompt bat_2 refused by Codex: Codex is busy",
		"mem_a land bat_3 received", "mem_a prompt bat_3 sent to Codex", "mem_a land_dropped bat_3: Codex needs you.",
	}
	if strings.Join(texts, "|") != strings.Join(want, "|") {
		t.Fatalf("got:\n%s", strings.Join(texts, "\n"))
	}
}

// T-4: every shipping app's landing is traced under its own name.
func TestDeliveryTraceNamesEachApp(t *testing.T) {
	root := t.TempDir()
	tr := newDeliveryTrace(root)
	for id, name := range map[string]string{
		config.ClaudeAdapterID: "Claude Code", config.CodexAdapterID: "Codex",
		config.CopilotAdapterID: "Copilot", config.OpenCodeAdapterID: "OpenCode",
	} {
		member := "mem_" + id
		tr.apps.Store(member, appName(id))
		tr.received(member, "r", "bat_x")
		tr.handedOver(member, "r", nil)
		if v, _ := tr.landings.Load(member + "/r"); v.(landing).app != name {
			t.Errorf("%s: app %q, want %q", id, v.(landing).app, name)
		}
	}
	tr.close()
	raw, _ := os.ReadFile(filepath.Join(root, ".teamup", "logs", "plugins", "teamup.session-manager.trace"))
	for _, name := range []string{"Claude Code", "Codex", "Copilot", "OpenCode"} {
		if !strings.Contains(string(raw), "sent to "+name+"\n") {
			t.Errorf("no row for %s:\n%s", name, raw)
		}
	}
}
