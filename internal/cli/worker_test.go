package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestWorkerBindingCommandsUseExplicitSelectorsAndFreshRevision(t *testing.T) {
	for _, test := range []struct {
		args    []string
		verb    string
		binding string
	}{
		{[]string{"list", "--json"}, "list", ""},
		{[]string{"show", "bnd_exact", "--json"}, "show", "bnd_exact"},
		{[]string{"pause", "bnd_exact", "--yes", "--json"}, "pause", "bnd_exact"},
		{[]string{"resume", "bnd_exact", "--yes"}, "resume", "bnd_exact"},
		{[]string{"stop-task", "bnd_exact", "--yes", "--json"}, "stop-task", "bnd_exact"},
	} {
		command, err := parseWorkerCommand(test.args)
		if err != nil || command.verb != test.verb || command.bindingID != test.binding {
			t.Fatalf("args=%v command=%+v err=%v", test.args, command, err)
		}
	}
	for _, args := range [][]string{
		{"list", "bnd_exact"}, {"list", "--yes"}, {"show", "--yes"},
		{"pause", "one", "two"}, {"resume", "--harness", "codex"},
		{"stop-task", "one", "two"}, {"stop-task", "--native-id", "native"},
		{"pause", " bnd_exact", "--yes"},
	} {
		if _, err := parseWorkerCommand(args); err == nil {
			t.Fatalf("accepted invalid worker binding arguments: %v", args)
		}
	}
	for _, args := range [][]string{{"show"}, {"pause", "--yes"}, {"resume", "bnd_exact"}, {"stop-task", "--yes"}, {"stop-task", "bnd_exact"}} {
		var output, diagnostic bytes.Buffer
		if code := RunWithIO(append([]string{"worker"}, args...), os.Getenv, strings.NewReader(""), &output, &diagnostic); code != ExitUsage || output.Len() != 0 {
			t.Fatalf("args=%v exit=%d output=%q diagnostic=%q", args, code, output.String(), diagnostic.String())
		}
	}
	for _, verb := range []string{"pause", "resume", "stop-task"} {
		arguments, err := workerMutationArguments(verb, workerBinding{BindingID: "bnd_exact", Revision: 37, AdapterID: "codex-app-server", PauseState: "pausing"}, true)
		if err != nil || arguments[1] != "teamup.session-manager" || arguments[len(arguments)-1] != "--json" {
			t.Fatalf("verb=%s arguments=%v err=%v", verb, arguments, err)
		}
		wantOperation := "controller.pause"
		if verb == "resume" {
			wantOperation = "controller.acquire"
		} else if verb == "stop-task" {
			wantOperation = "controller.stop-task"
		}
		if arguments[2] != wantOperation {
			t.Fatalf("verb=%s operation=%s", verb, arguments[2])
		}
		var input struct {
			BindingID        string `json:"binding_id"`
			ExpectedRevision int64  `json:"expected_revision"`
		}
		if err := json.Unmarshal([]byte(arguments[4]), &input); err != nil || input.BindingID != "bnd_exact" || input.ExpectedRevision != 37 {
			t.Fatalf("verb=%s input=%+v err=%v", verb, input, err)
		}
	}
	if _, err := workerMutationArguments("resume", workerBinding{BindingID: "bnd_exact"}, false); err == nil {
		t.Fatal("accepted mutation without an inspected revision")
	}
	for _, binding := range []workerBinding{
		{BindingID: "bnd_exact", Revision: 37, AdapterID: "claude", PauseState: "pausing"},
		{BindingID: "bnd_exact", Revision: 37, AdapterID: "codex-app-server", PauseState: "paused"},
		{BindingID: "bnd_exact", Revision: 37, AdapterID: "codex-app-server", PauseState: "none"},
	} {
		if canStopWorkerTask(binding) {
			t.Fatalf("stop-task offered for ineligible binding: %+v", binding)
		}
		if _, err := workerMutationArguments("stop-task", binding, false); err == nil {
			t.Fatalf("stop-task accepted ineligible binding: %+v", binding)
		}
	}
}

func TestWorkerBindingMenuUsesCurrentManagerBindings(t *testing.T) {
	bindings := []json.RawMessage{
		json.RawMessage(`{"binding_id":"bnd_first","revision":2,"profile_id":"alpha","controller_state":"ready","pause_state":"none"}`),
		json.RawMessage(`{"binding_id":"bnd_second","revision":8,"profile_id":"beta","controller_state":"none","pause_state":"paused"}`),
	}
	var output bytes.Buffer
	selected, err := promptWorkerBinding(bindings, bufio.NewReader(strings.NewReader("2\n")), &output)
	if err != nil || selected != "bnd_second" || !strings.Contains(output.String(), "[2] bnd_second") {
		t.Fatalf("selected=%q output=%q err=%v", selected, output.String(), err)
	}
	if _, err := promptWorkerBinding(nil, bufio.NewReader(strings.NewReader("")), &output); err == nil {
		t.Fatal("empty manager list was selectable")
	}
}

func TestWorkerStopTaskHelpDescribesSeparateAction(t *testing.T) {
	page, ok := resolveHelp([]string{"worker", "stop-task"})
	if !ok || !strings.Contains(page, "while Pause is pausing") || !strings.Contains(page, "does not dismiss the worker") {
		t.Fatalf("stop-task help=%q available=%t", page, ok)
	}
}

func TestWorkerCommandGrammarAndNonInteractiveGate(t *testing.T) {
	command, err := parseWorkerCommand([]string{"spawn", "--harness", "codex", "--model", "gpt-luna", "--effort", "low", "--yes", "--json"})
	if err != nil || command.verb != "spawn" || command.harness != "codex" || command.model != "gpt-luna" || command.effort != "low" || !command.yes || !command.json {
		t.Fatalf("command = %#v, %v", command, err)
	}
	for _, arguments := range [][]string{{"spawn", "--reference", "native"}, {"options", "--yes"}, {"enroll", "--harness"}, {"spawn", "--harness", "codex", "--harness", "claude"}} {
		if _, err := parseWorkerCommand(arguments); err == nil {
			t.Fatalf("accepted invalid worker arguments: %v", arguments)
		}
	}
	var output, diagnostic bytes.Buffer
	if code := RunWithIO([]string{"worker", "spawn"}, os.Getenv, strings.NewReader(""), &output, &diagnostic); code != ExitUsage || !strings.Contains(diagnostic.String(), "--harness is required") {
		t.Fatalf("non-TTY exit=%d output=%q diagnostic=%q", code, output.String(), diagnostic.String())
	}
}

func TestWorkerChoicesUseAdvertisedCatalogAndAllowProviderDefaultForUnverifiedHarness(t *testing.T) {
	if supportsWorkerEnrollment("claude") || !supportsWorkerEnrollment("codex") || !supportsWorkerEnrollment("copilot") || !supportsWorkerEnrollment("opencode") {
		t.Fatal("enrollment menu diverges from the supported exact-resume adapters")
	}
	reason := "model and effort cannot be enumerated"
	options := workerOptions{ObservedAt: "2026-09-25T00:00:00Z", Harnesses: []workerHarnessOption{
		{HarnessID: "codex", AvailabilityCode: "ready", ModelSelection: "catalog", Models: []workerModelOption{{Model: "luna", ReasoningEfforts: []string{"low", "high"}}, {Model: "sol", ReasoningEfforts: []string{"medium"}}}},
		{HarnessID: "claude", AvailabilityCode: "unverified", ModelSelection: "unavailable", Reason: &reason, Models: []workerModelOption{}},
		{HarnessID: "copilot", AvailabilityCode: "setup_required", ModelSelection: "unavailable", Models: []workerModelOption{}},
	}}
	var output bytes.Buffer
	command := workerCommand{verb: "spawn"}
	if err := promptWorkerChoices(&command, options, bufio.NewReader(strings.NewReader("1\n2\n1\n")), &output); err != nil {
		t.Fatal(err)
	}
	if command.harness != "codex" || command.model != "sol" || command.effort != "medium" || command.profile != "" {
		t.Fatalf("catalog choices = %#v", command)
	}
	if !strings.Contains(output.String(), "[unavailable] copilot") {
		t.Fatalf("unavailable harness not explained: %q", output.String())
	}
	command = workerCommand{verb: "enroll"}
	output.Reset()
	if err := promptWorkerChoices(&command, options, bufio.NewReader(strings.NewReader("1\n0\n")), &output); err != nil {
		t.Fatal(err)
	}
	if command.harness != "codex" || command.profile != "" || command.model != "" || strings.Contains(output.String(), "claude") {
		t.Fatalf("enrollment choices = %#v output=%q", command, output.String())
	}
	command = workerCommand{verb: "spawn"}
	output.Reset()
	if err := promptWorkerChoices(&command, options, bufio.NewReader(strings.NewReader("2\n\n")), &output); err != nil {
		t.Fatal(err)
	}
	if command.harness != "claude" || command.profile != "" || command.model != "" {
		t.Fatalf("provider default choices = %#v", command)
	}
}
