package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

type workerOptions struct {
	ObservedAt string                `json:"observed_at"`
	Harnesses  []workerHarnessOption `json:"harnesses"`
}
type workerHarnessOption struct {
	HarnessID              string              `json:"harness_id"`
	AvailabilityCode       string              `json:"availability_code"`
	Reason                 *string             `json:"reason"`
	ModelSelection         string              `json:"model_selection"`
	DefaultModel           *string             `json:"default_model"`
	DefaultReasoningEffort *string             `json:"default_reasoning_effort"`
	Models                 []workerModelOption `json:"models"`
}
type workerModelOption struct {
	Model            string   `json:"model"`
	ReasoningEfforts []string `json:"reasoning_efforts"`
}

type workerCommand struct {
	verb, harness, model, effort, profile, nativeID string
	json, yes                                       bool
}

func runWorker(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	command, err := parseWorkerCommand(args)
	if err != nil {
		return pluginUsageError(stderr, hasJSONFlag(args), err.Error())
	}
	if command.verb == "options" {
		options, code := fetchWorkerOptions(command.harness, stdout, stderr)
		if code != ExitOK {
			return code
		}
		if command.json {
			return writePluginJSON(stdout, stderr, "worker.options", map[string]any{"options": options})
		}
		writeWorkerOptions(stdout, options)
		return ExitOK
	}
	interactive := interactiveInput(stdin)
	reader := bufio.NewReader(stdin)
	if command.harness == "" {
		if command.json || !interactive {
			return pluginUsageError(stderr, command.json, "--harness is required without an interactive terminal; run teamup worker options to inspect choices")
		}
		options, code := fetchWorkerOptions("", stdout, stderr)
		if code != ExitOK {
			return code
		}
		if err := promptWorkerChoices(&command, options, reader, stdout); err != nil {
			return pluginUsageError(stderr, false, err.Error())
		}
	}
	if command.verb == "enroll" && !supportsWorkerEnrollment(command.harness) {
		return pluginUsageError(stderr, command.json, "exact enrollment is not supported by this harness")
	}
	if command.verb == "enroll" && command.nativeID == "" {
		if command.json || !interactive {
			return pluginUsageError(stderr, command.json, "--native-id is required for non-interactive enrollment")
		}
		_, _ = fmt.Fprint(stdout, "Exact existing native conversation ID: ")
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return pluginUsageError(stderr, false, "could not read native conversation ID")
		}
		command.nativeID = strings.TrimSpace(line)
		if command.nativeID == "" {
			return pluginUsageError(stderr, false, "native conversation ID is required")
		}
	}
	if !command.yes && !interactive {
		return pluginUsageError(stderr, command.json, "worker creation or enrollment requires --yes without an interactive terminal")
	}
	input := map[string]any{"harness_id": command.harness}
	if command.model != "" {
		input["model"] = command.model
	}
	if command.effort != "" {
		input["reasoning_effort"] = command.effort
	}
	if command.profile != "" {
		input["profile_id"] = command.profile
	}
	if command.verb == "enroll" {
		input["native_conversation_id"] = command.nativeID
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return pluginUsageError(stderr, command.json, "could not encode worker choices")
	}
	arguments := []string{"invoke", "teamup.session-manager", "worker." + command.verb, "--input", string(encoded)}
	if command.yes {
		arguments = append(arguments, "--yes")
	}
	if command.json {
		arguments = append(arguments, "--json")
	}
	return runService(arguments, reader, stdout, stderr)
}

func parseWorkerCommand(args []string) (workerCommand, error) {
	usage := "usage: teamup worker options [--harness ID] [--json] | spawn [--harness ID] [--model ID] [--effort ID] [--profile ID] [--yes] [--json] | enroll [--harness ID] [--native-id ID] [--model ID] [--effort ID] [--profile ID] [--yes] [--json]"
	if len(args) == 0 {
		return workerCommand{}, errors.New(usage)
	}
	command := workerCommand{verb: args[0]}
	if command.verb != "options" && command.verb != "spawn" && command.verb != "enroll" {
		return workerCommand{}, errors.New(usage)
	}
	seen := map[string]bool{}
	for index := 1; index < len(args); index++ {
		flag := args[index]
		if seen[flag] {
			return workerCommand{}, fmt.Errorf("%s was specified more than once", flag)
		}
		seen[flag] = true
		switch flag {
		case "--json":
			command.json = true
		case "--yes":
			command.yes = true
		case "--harness", "--model", "--effort", "--profile", "--native-id":
			if index+1 == len(args) || strings.HasPrefix(args[index+1], "--") {
				return workerCommand{}, fmt.Errorf("%s requires one value", flag)
			}
			index++
			value := args[index]
			if value == "" {
				return workerCommand{}, fmt.Errorf("%s requires one value", flag)
			}
			switch flag {
			case "--harness":
				command.harness = value
			case "--model":
				command.model = value
			case "--effort":
				command.effort = value
			case "--profile":
				command.profile = value
			case "--native-id":
				command.nativeID = value
			}
		default:
			return workerCommand{}, errors.New(usage)
		}
	}
	if command.verb == "options" && (command.model != "" || command.effort != "" || command.profile != "" || command.nativeID != "" || command.yes) {
		return workerCommand{}, errors.New(usage)
	}
	if command.verb == "spawn" && command.nativeID != "" {
		return workerCommand{}, errors.New(usage)
	}
	for _, value := range []string{command.harness, command.model, command.effort, command.profile, command.nativeID} {
		if strings.TrimSpace(value) != value || strings.IndexByte(value, 0) >= 0 {
			return workerCommand{}, errors.New("worker choices must be non-empty canonical values")
		}
	}
	return command, nil
}

func fetchWorkerOptions(harness string, stdout, stderr io.Writer) (workerOptions, int) {
	input := map[string]any{}
	if harness != "" {
		input["harness_id"] = harness
	}
	encoded, _ := json.Marshal(input)
	var output bytes.Buffer
	code := runService([]string{"invoke", "teamup.session-manager", "worker.spawn-options", "--input", string(encoded), "--json"}, strings.NewReader(""), &output, stderr)
	if code != ExitOK {
		return workerOptions{}, code
	}
	var envelope struct {
		Command struct {
			Result workerOptions `json:"result"`
		} `json:"command"`
	}
	if err := json.Unmarshal(output.Bytes(), &envelope); err != nil || envelope.Command.Result.ObservedAt == "" || envelope.Command.Result.Harnesses == nil {
		return workerOptions{}, commandError(stderr, "read worker launch options", errors.New("session manager returned an invalid launch catalog"))
	}
	return envelope.Command.Result, ExitOK
}

func writeWorkerOptions(output io.Writer, options workerOptions) {
	_, _ = fmt.Fprintf(output, "Worker launch choices observed at %s (not a reservation):\n", options.ObservedAt)
	for _, harness := range options.Harnesses {
		reason := ""
		if harness.Reason != nil {
			reason = " — " + *harness.Reason
		}
		_, _ = fmt.Fprintf(output, "  %s: %s, model selection %s%s\n", harness.HarnessID, harness.AvailabilityCode, harness.ModelSelection, reason)
		for _, model := range harness.Models {
			_, _ = fmt.Fprintf(output, "    %s (efforts: %s)\n", model.Model, strings.Join(model.ReasoningEfforts, ", "))
		}
	}
}

func promptWorkerChoices(command *workerCommand, options workerOptions, reader *bufio.Reader, stdout io.Writer) error {
	selectable := make([]workerHarnessOption, 0, len(options.Harnesses))
	_, _ = fmt.Fprintf(stdout, "Choose a harness (choices observed at %s):\n", options.ObservedAt)
	for _, harness := range options.Harnesses {
		if command.verb == "enroll" && !supportsWorkerEnrollment(harness.HarnessID) {
			continue
		}
		usable := harness.AvailabilityCode == "ready" && harness.ModelSelection != "unavailable" || harness.AvailabilityCode == "unverified" && harness.ModelSelection == "unavailable"
		label := "unavailable"
		if usable {
			selectable = append(selectable, harness)
			label = strconv.Itoa(len(selectable))
		}
		reason := ""
		if harness.Reason != nil {
			reason = " — " + *harness.Reason
		}
		_, _ = fmt.Fprintf(stdout, "  [%s] %s (%s)%s\n", label, harness.HarnessID, harness.AvailabilityCode, reason)
	}
	if len(selectable) == 0 {
		return errors.New("no harness has selectable launch choices")
	}
	index, err := promptWorkerIndex(reader, stdout, len(selectable), "Harness")
	if err != nil {
		return err
	}
	selected := selectable[index]
	command.harness = selected.HarnessID
	if selected.ModelSelection == "unavailable" {
		_, _ = fmt.Fprint(stdout, "Named profile ID (optional; blank uses provider defaults): ")
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		command.profile = strings.TrimSpace(line)
		return nil
	}
	if selected.ModelSelection == "catalog" {
		if len(selected.Models) == 0 {
			return errors.New("harness returned no model choices")
		}
		_, _ = fmt.Fprintln(stdout, "Choose a model:")
		if command.verb == "enroll" {
			_, _ = fmt.Fprintln(stdout, "  [0] Keep the existing conversation's observed settings")
		}
		for index, model := range selected.Models {
			_, _ = fmt.Fprintf(stdout, "  [%d] %s\n", index+1, model.Model)
		}
		choice, err := promptWorkerIndexAllowZero(reader, stdout, len(selected.Models), "Model")
		if err != nil {
			return err
		}
		if choice == 0 {
			if command.verb == "enroll" {
				return nil
			}
			return errors.New("a model choice is required")
		}
		model := selected.Models[choice-1]
		command.model = model.Model
		if len(model.ReasoningEfforts) > 0 {
			_, _ = fmt.Fprintln(stdout, "Reasoning effort:")
			_, _ = fmt.Fprintln(stdout, "  [0] Use harness default")
			for index, effort := range model.ReasoningEfforts {
				_, _ = fmt.Fprintf(stdout, "  [%d] %s\n", index+1, effort)
			}
			choice, err := promptWorkerIndexAllowZero(reader, stdout, len(model.ReasoningEfforts), "Effort")
			if err != nil {
				return err
			}
			if choice > 0 {
				command.effort = model.ReasoningEfforts[choice-1]
			}
		}
	}
	if selected.ModelSelection == "explicit" {
		prompt := "Exact native model ID"
		if selected.DefaultModel != nil {
			prompt += " (blank uses observed default " + *selected.DefaultModel + ")"
		}
		_, _ = fmt.Fprintf(stdout, "%s: ", prompt)
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		command.model = strings.TrimSpace(line)
		if command.model == "" && selected.DefaultModel == nil {
			return errors.New("an exact native model ID is required")
		}
	}
	return nil
}

func supportsWorkerEnrollment(harnessID string) bool {
	switch harnessID {
	case "codex", "copilot", "opencode":
		return true
	default:
		return false
	}
}

func promptWorkerIndex(reader *bufio.Reader, output io.Writer, maximum int, label string) (int, error) {
	choice, err := promptWorkerIndexAllowZero(reader, output, maximum, label)
	if err != nil {
		return 0, err
	}
	if choice == 0 {
		return 0, errors.New("a choice is required")
	}
	return choice - 1, nil
}
func promptWorkerIndexAllowZero(reader *bufio.Reader, output io.Writer, maximum int, label string) (int, error) {
	_, _ = fmt.Fprintf(output, "%s number: ", label)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	choice, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || choice < 0 || choice > maximum {
		return 0, fmt.Errorf("invalid %s choice", strings.ToLower(label))
	}
	return choice, nil
}
