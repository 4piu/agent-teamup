package hostservice

import (
	"errors"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// T-2/T-4 (host half): a landing leaves received, sent and turn-started rows
// with the batch ID, and a refusal and a drop leave theirs.
func TestDeliveryTraceRecordsEachHostHop(t *testing.T) {
	root := t.TempDir()
	if runtime.GOOS == "windows" {
		if _, err := project.Init(t.Context(), root); err != nil {
			t.Fatal(err)
		}
	}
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
	adaptertest.CheckPrivateFile(t, path)
	var texts []string
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		_, text, _ := strings.Cut(l, " ")
		texts = append(texts, text)
	}
	want := []string{
		"mem_a land bat_1 received", "mem_a prompt bat_1 sent to Codex", "mem_a turn started for bat_1",
		"mem_a land bat_2 received", "mem_a prompt bat_2 refused by Codex: reason not recorded",
		"mem_a land bat_3 received", "mem_a prompt bat_3 sent to Codex", "mem_a land_dropped bat_3: Codex needs you.",
	}
	if strings.Join(texts, "|") != strings.Join(want, "|") {
		t.Fatalf("got:\n%s", strings.Join(texts, "\n"))
	}
}

// T-4: every shipping app's landing is traced under its own name.
func TestDeliveryTraceNamesEachApp(t *testing.T) {
	root := t.TempDir()
	if runtime.GOOS == "windows" {
		if _, err := project.Init(t.Context(), root); err != nil {
			t.Fatal(err)
		}
	}
	tr := newDeliveryTrace(root)
	for id, name := range map[string]string{
		config.ClaudeAdapterID: "Claude Code", config.CodexAdapterID: "Codex",
		config.CopilotAdapterID: "Copilot", config.OpenCodeAdapterID: "OpenCode",
	} {
		member := "mem_" + id
		tr.apps.Store(member, appName(id))
		tr.received(member, "r", "bat_x")
		tr.handedOver(member, "r", nil)
		if l := tr.landings[member+"/r"]; l == nil || l.app != name {
			t.Errorf("%s: landing %+v, want app %q", id, l, name)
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

// TF-5: the end of the turn that took a landing follows its "turn started" row.
func TestDeliveryTraceRecordsHowEachTurnEnded(t *testing.T) {
	root := t.TempDir()
	if runtime.GOOS == "windows" {
		if _, err := project.Init(t.Context(), root); err != nil {
			t.Fatal(err)
		}
	}
	tr := newDeliveryTrace(root)
	tr.apps.Store("mem_a", "Codex")
	for _, r := range []string{"r1", "r2"} {
		tr.received("mem_a", r, "bat_"+r)
		tr.handedOver("mem_a", r, nil)
		tr.settled("mem_a", r, true, "")
	}
	tr.turnEnded("mem_a", "r2", "failed")  // paired by request, not by age
	tr.turnEnded("mem_a", "", "completed") // an app that names no request ends the oldest open turn
	tr.turnEnded("mem_a", "r9", "limited") // no landing: no row
	tr.close()
	raw, _ := os.ReadFile(filepath.Join(root, ".teamup", "logs", "plugins", "teamup.session-manager.trace"))
	var texts []string
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		_, text, _ := strings.Cut(l, " ")
		texts = append(texts, text)
	}
	want := "mem_a land bat_r1 received|mem_a prompt bat_r1 sent to Codex|mem_a turn started for bat_r1|mem_a land bat_r2 received|mem_a prompt bat_r2 sent to Codex|mem_a turn started for bat_r2|mem_a turn ended for bat_r2: failed|mem_a turn ended for bat_r1: completed"
	if strings.Join(texts, "|") != want {
		t.Fatalf("got:\n%s", strings.Join(texts, "\n"))
	}
}
