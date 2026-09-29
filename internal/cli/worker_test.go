package cli

import (
	"bufio"
	"bytes"
	"os"
	"strings"
	"testing"
)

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
