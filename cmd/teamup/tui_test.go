package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/cli"
	"github.com/4piu/agent-teamup/internal/project"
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

func TestNoArgumentNonTTYReportsUnboundFolder(t *testing.T) {
	t.Chdir(t.TempDir())
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	os.Stdout = w
	err = run(nil)
	_ = w.Close()
	os.Stdout = old
	const want = "Teamup isn't set up in this folder.\n  teamup setup    Set it up and start the room\nAll commands: teamup help\n"
	got, readErr := io.ReadAll(r)
	if err != nil || readErr != nil || string(got) != want {
		t.Fatalf("err=%v read=%v output=%q", err, readErr, got)
	}
}

func TestNoArgumentPTYLaunchesTUI(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "teamup")
	build := exec.Command("go", "build", "-o", binary, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	// Run outside the source checkout so an existing .teamup project cannot
	// replace the fresh-project setup screen this test exercises.
	runNoArgumentPTY(t, binary, t.TempDir())
}

func TestQuoteArgvIsLosslessAndUsesOneCommand(t *testing.T) {
	got := quoteArgv("/tmp/team up", []string{"service", "a b", "x'y", "$(touch nope)", ""})
	want := `'/tmp/team up' service 'a b' 'x'"'"'y' '$(touch nope)' ''`
	if got != want {
		t.Fatalf("quote=%q want=%q", got, want)
	}
}

func TestNothingRunsBeforeConfirmation(t *testing.T) {
	m := newTUIModel("/definitely/not/executed")
	m.setAction(tuiAction{ID: "server-up", Argv: []string{"start"}})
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
	m.setAction(tuiAction{Destructive: true, Argv: []string{"delete", "--yes"}, ExitOnSuccess: true})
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
	for _, id := range []string{"init", "install", "connector", "pause", "resume", "stop-task", "configure-worker", "server-up", "server-down", "server-status", "plugin-enable", "plugin-disable", "configure", "diagnostics", "version", "help", "destroy", "webui"} {
		if len(actionCommandSamples[id]) == 0 {
			t.Errorf("missing %s", id)
		}
	}
}

func TestActionMappingsResolveThroughRealCLIHelpParser(t *testing.T) {
	core := map[string]bool{"connector": true, "agent": true, "service": true, "start": true, "stop": true, "status": true, "plugin": true, "check": true, "open": true}
	manager := map[string]bool{"init": true, "install": true, "version": true, "help": true, "delete": true}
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
	if len(m.followups) != 0 {
		t.Fatal("leaked connector queue")
	}
}

func TestSetupCoreSourceChooserReopensAfterEscape(t *testing.T) {
	m := newTUIModel("/bin/true")
	m.screen, m.setupIndex = screenSetup, 1
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.screen != screenSelect || m.panels[0].purpose != "core-source" {
		t.Fatalf("core source was not selected: %v %v", m.screen, m.panels)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.screen != screenSetup || m.setupIndex != 1 || m.setup[1].state != setupPending {
		t.Fatalf("escape changed setup progress: %+v", m.setup)
	}
}

func TestSessionManagerDisableUsesTypedConfirmationAndYesArg(t *testing.T) {
	m := newTUIModel("/bin/true")
	m.tab, m.screen = pluginsTab, screenHome
	m.plugins = []tuiAction{{Label: "teamup.session-manager", Enabled: true}}
	m.Update(tea.KeyMsg{Type: tea.KeySpace})
	if m.screen != screenTypedConfirm || m.action.Argv[len(m.action.Argv)-1] != "--yes" {
		t.Fatalf("unsafe disable: screen=%v argv=%q", m.screen, m.action.Argv)
	}
}

// LR-U1: the status address comes from the web plugin's release data path.
func TestLRStatusShowsWebAddress(t *testing.T) {
	for _, tc := range []struct{ name, data, want string }{
		{"present", `{"port":4321}`, "http://127.0.0.1:4321/"},
		{"absent", "", "unknown"},
		{"bad", `{`, "unknown"},
		{"zero", `{"port":0}`, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if _, err := project.Init(context.Background(), root); err != nil {
				t.Fatal(err)
			}
			if tc.data != "" {
				path := filepath.Join(root, ".teamup", "data", "plugins", "teamup.webui", "listen.json")
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if got := inspectTUIStatus(root).WebUI; got != tc.want {
				t.Fatalf("WebUI=%q, want %q", got, tc.want)
			}
		})
	}
}
