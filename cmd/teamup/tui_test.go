package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/cli"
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

func TestNoArgumentPTYLaunchesTUI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script PTY fixture")
	}
	script, err := exec.LookPath("script")
	if err != nil {
		t.Skip("script command unavailable")
	}
	binary := filepath.Join(t.TempDir(), "teamup")
	build := exec.Command("go", "build", "-o", binary, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, script, "-qec", binary, "/dev/null")
	// Run outside the source checkout so an existing .teamup project cannot
	// replace the fresh-project setup screen this test exercises.
	command.Dir = t.TempDir()
	command.Stdin = strings.NewReader("q")
	output, err := command.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatal("TUI did not exit from PTY input")
	}
	if err != nil {
		t.Fatalf("PTY launch: %v\n%s", err, output)
	}
	if !bytes.Contains(output, []byte("Setup guide")) {
		t.Fatalf("no TUI setup screen: %q", output)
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

func TestActionMappingsResolveThroughRealCLIHelpParser(t *testing.T) {
	core := map[string]bool{"connector": true, "worker": true, "service": true, "server": true, "plugin": true, "diagnostics": true, "webui": true}
	manager := map[string]bool{"init": true, "install": true, "configure": true, "version": true, "help": true, "destroy": true}
	for id, argv := range actionCommandSamples {
		if len(argv) == 0 {
			t.Fatalf("%s has no argv", id)
		}
		var stdout, stderr bytes.Buffer
		switch {
		case core[argv[0]]:
			if code := cli.Run([]string{"help", argv[0]}, func(string) string { return "" }, &stdout, &stderr); code != cli.ExitOK {
				t.Fatalf("%s does not resolve through core CLI: %s", id, stderr.String())
			}
		case manager[argv[0]]:
			if argv[0] != "help" {
				if err := runHelp([]string{argv[0]}); err != nil {
					t.Fatalf("%s does not resolve through manager CLI: %v", id, err)
				}
			}
		default:
			t.Fatalf("%s maps to unknown command %q", id, argv[0])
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

func TestConnectorBatchConfirmsEveryArgvAndClearsOnExit(t *testing.T) {
	m := newTUIModel("/bin/true")
	m.screen, m.setupIndex = screenSetup, 2
	m.harnesses = []harnessChoice{{id: "claude", available: true, selected: true}, {id: "codex", available: true, selected: true}}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.screen != screenConfirm || len(m.followups) != 1 {
		t.Fatalf("first confirm screen=%v followups=%d", m.screen, len(m.followups))
	}
	first := append([]string(nil), m.action.Argv...)
	m.Update(childEvent{done: true})
	if m.screen != screenConfirm || reflect.DeepEqual(first, m.action.Argv) {
		t.Fatalf("second command was not separately confirmed: %q", m.action.Argv)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if len(m.followups) != 0 || len(m.pending) != 0 {
		t.Fatal("leaked connector queue")
	}
}

func TestConfigureRetryReusesCapturedArgv(t *testing.T) {
	m := newTUIModel("/bin/false")
	m.status.Initialized = true
	m.action = tuiAction{ID: "configure-worker", Argv: []string{"service", "invoke", "teamup.session-manager", "worker.configure", "--idempotency-key", "same"}}
	m.result = "Failed: uncertain"
	m.screen = screenResult
	before := append([]string(nil), m.action.Argv...)
	m.Update(tea.KeyMsg{Runes: []rune{'r'}, Type: tea.KeyRunes})
	if m.screen != screenConfirm || !reflect.DeepEqual(before, m.action.Argv) {
		t.Fatalf("retry changed argv: %q", m.action.Argv)
	}
}

func TestSetupBackDoesNotSkipStepAndCoreSourceIsSelected(t *testing.T) {
	m := newTUIModel("/bin/true")
	m.screen, m.setupIndex = screenSetup, 1
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.setupIndex != 0 || m.setup[1].state != setupPending {
		t.Fatalf("back skipped step: %+v", m.setup)
	}
	m.setupIndex = 1
	m.screen = screenSetup
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.screen != screenSelect || m.selectPurpose != "core-source" {
		t.Fatalf("core source was not selected: %v %q", m.screen, m.selectPurpose)
	}
}

func TestHomeUsesStateBackedSelectsAndMouseClickActivates(t *testing.T) {
	m := newTUIModel("/bin/true")
	m.status.Initialized = true
	m.openHome()
	m.chooseHome(tuiAction{ID: "connect"})
	if m.screen != screenSelect {
		t.Fatal("connect opened a text field")
	}
	m.menu.Select(0)
	m.Update(tea.MouseMsg{X: 2, Y: 8, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.screen != screenConfirm && m.screen != screenResult {
		t.Fatalf("mouse click did not activate item: %v", m.screen)
	}
}

func TestSessionManagerDisableUsesTypedConfirmationAndYesArg(t *testing.T) {
	m := newTUIModel("/bin/true")
	m.selectPurpose = "plugin-action"
	m.formBinding = "teamup.session-manager"
	m.chooseSelected(tuiAction{ID: "plugin-disable", Argv: []string{"plugin", "disable", "teamup.session-manager", "--yes"}})
	if m.screen != screenTypedConfirm || m.action.Argv[len(m.action.Argv)-1] != "--yes" {
		t.Fatalf("unsafe disable: screen=%v argv=%q", m.screen, m.action.Argv)
	}
}
