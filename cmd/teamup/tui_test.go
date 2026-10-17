package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func TestNoArgTerminalRequiresBothFileDescriptors(t *testing.T) {
	inR, inW, _ := os.Pipe()
	defer inR.Close()
	defer inW.Close()
	outR, outW, _ := os.Pipe()
	defer outR.Close()
	defer outW.Close()
	if noArgTerminal(inR, outW) {
		t.Fatal("pipes were treated as a terminal")
	}
}

func TestNoArgumentNonTTYOutputIsUnchanged(t *testing.T) {
	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	err := run(nil)
	_ = w.Close()
	os.Stdout = old
	got, _ := os.ReadFile("/dev/null")
	_ = got
	buf := make([]byte, len(commandIndex)+1)
	n, _ := r.Read(buf)
	_ = r.Close()
	if err != nil || string(buf[:n]) != commandIndex {
		t.Fatalf("err=%v output=%q", err, string(buf[:n]))
	}
}

func TestQuoteArgvIsLosslessAndUsesOneCommand(t *testing.T) {
	got := quoteArgv("/tmp/team up", []string{"service", "a b", "x'y", "$(touch nope)", ""})
	want := `'/tmp/team up' service 'a b' 'x'"'"'y' '$(touch nope)' ''`
	if got != want {
		t.Fatalf("quote=%q want=%q", got, want)
	}
}

func TestConfigureWorkerArgumentsHaveFrozenJSONOrder(t *testing.T) {
	argv, err := configureWorkerArgv("bind-1", 7, "sonnet", "high", "once")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"service", "invoke", "teamup.session-manager", "worker.configure", "--input", `{"binding_id":"bind-1","expected_revision":7,"model":"sonnet","reasoning_effort":"high"}`, "--idempotency-key", "once", "--yes"}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("argv=%q", argv)
	}
	without, _ := configureWorkerArgv("bind-1", 7, "sonnet", "", "once")
	if strings.Contains(without[5], "reasoning_effort") {
		t.Fatalf("optional effort present: %s", without[5])
	}
}

func TestFixedHomeOrderAndUnknownStatus(t *testing.T) {
	status := tuiStatus{Server: "unknown"}
	actions := fixedHomeActions(status)
	want := []string{"webui", "connect", "spawn", "workers", "server-up", "server-down", "server-status", "plugins", "configure", "diagnostics", "version", "help", "destroy"}
	got := make([]string, len(actions))
	for i, a := range actions {
		got[i] = a.ID
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("order=%v", got)
	}
	if actions[4].DisabledReason != "" || actions[5].DisabledReason != "" {
		t.Fatal("unknown status incorrectly disabled a server action")
	}
}

func TestSetupDependenciesRemainDistinct(t *testing.T) {
	m := newTUIModel("teamup")
	m.status.Initialized = false
	m.screen = screenSetup
	m.advanceSetup(setupSkipped)
	if m.setup[0].state != setupSkipped {
		t.Fatal("init was not skipped")
	}
	for _, s := range m.setup[1:] {
		if s.state != setupUnavailable {
			t.Fatalf("dependent step=%s", s.state)
		}
	}
	if m.screen != screenSummary {
		t.Fatalf("screen=%v", m.screen)
	}
}

func TestNothingRunsBeforeConfirmation(t *testing.T) {
	m := newTUIModel("/definitely/not/executed")
	m.setAction(tuiAction{ID: "version", Argv: []string{"version"}})
	if m.runner != nil || m.screen != screenConfirm {
		t.Fatal("action ran before confirmation")
	}
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(*tuiModel)
	if cmd != nil || m.runner != nil {
		t.Fatal("back from confirmation ran action")
	}
}

func TestDestroyNeedsTypedYesAndSuccessfulDestroyQuits(t *testing.T) {
	m := newTUIModel("teamup")
	m.status.Initialized = true
	m.setAction(tuiAction{Destructive: true, Argv: []string{"destroy", "--yes"}, ExitOnSuccess: true})
	if m.screen != screenTypedConfirm {
		t.Fatal("destroy skipped typed confirmation")
	}
	m.input.SetValue("no")
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(*tuiModel)
	if m.screen != screenResult || !strings.Contains(m.result, "cancelled") {
		t.Fatalf("result=%q", m.result)
	}
	m.action = tuiAction{ExitOnSuccess: true}
	m.screen = screenOutput
	updated, cmd := m.Update(childEvent{done: true})
	m = updated.(*tuiModel)
	if cmd == nil || !m.destroyed || m.result != "Teamup project destroyed." {
		t.Fatalf("successful destroy did not exit with final message: %+v", m)
	}
}

func TestCancellationReportActionTableCoversFrozenRows(t *testing.T) {
	for _, id := range []string{"init", "install", "connector", "spawn", "pause", "resume", "stop-task", "configure-worker", "server-up", "server-down", "server-status", "plugin-enable", "plugin-disable", "configure", "diagnostics", "version", "help", "destroy", "webui"} {
		if len(actionCommandSamples[id]) == 0 {
			t.Errorf("missing %s", id)
		}
	}
}

func TestInspectWorkerBuildsRevisionBoundCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "teamup")
	doc := map[string]any{"binding": map[string]any{"binding_id": "b-1", "revision": 9}}
	encoded, _ := json.Marshal(doc)
	script := "#!/bin/sh\nprintf '%s\\n' '" + string(encoded) + "'\n"
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	argv, err := inspectAndConfigureWorkerArgv(path, "b-1", "gpt-6", "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	if argv[0] != "service" || !strings.Contains(argv[5], `"expected_revision":9`) || !strings.HasPrefix(argv[7], "tui-") {
		t.Fatalf("argv=%q", argv)
	}
	if _, err := configureWorkerArgv("", 0, "", "", ""); err == nil {
		t.Fatal("invalid input accepted")
	}
}

func TestChildCancellationInterruptsAndWaits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("interrupt fixture")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "child")
	if err := os.WriteFile(path, []byte("#!/bin/sh\ntrap 'exit 7' INT\nwhile :; do sleep 1; done\n"), 0700); err != nil {
		t.Fatal(err)
	}
	r, err := startChild(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.cancel()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case event := <-r.events:
			if event.done {
				if event.err == nil {
					t.Fatal("interrupted child succeeded")
				}
				return
			}
		case <-timer.C:
			t.Fatal("cancel did not wait for child exit")
		}
	}
}
