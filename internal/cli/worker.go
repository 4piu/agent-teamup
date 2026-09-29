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
	verb, harness, model, effort, profile, nativeID, bindingID string
	json, yes                                                  bool
}

type workerBindingSummary struct {
	BindingID       string `json:"binding_id"`
	Revision        int64  `json:"revision"`
	BindingState    string `json:"binding_state"`
	PauseState      string `json:"pause_state"`
	ProfileID       string `json:"profile_id"`
	ControllerState string `json:"controller_state"`
	TurnState       string `json:"turn_state"`
}

type workerBinding struct {
	BindingID            string  `json:"binding_id"`
	Revision             int64   `json:"revision"`
	BindingState         string  `json:"binding_state"`
	PauseState           string  `json:"pause_state"`
	ProfileID            string  `json:"profile_id"`
	MemberID             *string `json:"member_id"`
	AdapterID            string  `json:"adapter_id"`
	SubjectNamespace     string  `json:"subject_namespace"`
	NativeConversationID *string `json:"native_conversation_id"`
	ConversationState    string  `json:"conversation_state"`
	ControllerState      string  `json:"controller_state"`
	TurnState            string  `json:"turn_state"`
	AttachmentState      string  `json:"attachment_state"`
}

type workerBindingPage struct {
	Bindings   []json.RawMessage `json:"bindings"`
	NextCursor *string           `json:"next_cursor"`
}

func runWorkerBindingCommand(command workerCommand, stdin io.Reader, stdout, stderr io.Writer) int {
	if command.verb == "list" {
		bindings, code := listWorkerBindings(command.json, stderr)
		if code != ExitOK {
			return code
		}
		if command.json {
			return writePluginJSON(stdout, stderr, "worker.list", map[string]any{"bindings": bindings})
		}
		if len(bindings) == 0 {
			_, _ = fmt.Fprintln(stdout, "No managed worker bindings.")
			return ExitOK
		}
		for _, raw := range bindings {
			var binding workerBindingSummary
			_ = json.Unmarshal(raw, &binding)
			_, _ = fmt.Fprintf(stdout, "%s  %s  profile=%s  controller=%s  pause=%s  turn=%s  revision=%d\n", binding.BindingID, binding.BindingState, binding.ProfileID, binding.ControllerState, binding.PauseState, binding.TurnState, binding.Revision)
		}
		return ExitOK
	}

	interactive := interactiveInput(stdin)
	if command.bindingID == "" && (command.json || !interactive) {
		return pluginUsageError(stderr, command.json, "BINDING is required without an interactive terminal; run teamup worker list to inspect bindings")
	}
	if (command.verb == "pause" || command.verb == "resume" || command.verb == "stop-task") && !command.yes && (command.json || !interactive) {
		return pluginUsageError(stderr, command.json, "worker pause, resume, or stop-task requires --yes without an interactive terminal")
	}
	reader := bufio.NewReader(stdin)
	if command.bindingID == "" {
		bindings, code := listWorkerBindings(false, stderr)
		if code != ExitOK {
			return code
		}
		if command.verb == "stop-task" {
			bindings, code = stopTaskChoices(bindings, stderr)
			if code != ExitOK {
				return code
			}
		}
		selected, err := promptWorkerBinding(bindings, reader, stdout)
		if err != nil {
			return pluginUsageError(stderr, false, err.Error())
		}
		command.bindingID = selected
	}
	result, binding, code := inspectWorkerBinding(command.bindingID, command.json, stderr)
	if code != ExitOK {
		return code
	}
	if command.verb == "show" {
		if command.json {
			return writePluginJSON(stdout, stderr, "worker.show", map[string]any{"binding": result})
		}
		_, _ = fmt.Fprintf(stdout, "Binding: %s (revision %d)\nProfile: %s\nAdapter: %s\nNative namespace: %s\n", binding.BindingID, binding.Revision, binding.ProfileID, binding.AdapterID, binding.SubjectNamespace)
		if binding.NativeConversationID != nil {
			_, _ = fmt.Fprintf(stdout, "Native conversation: %s\n", *binding.NativeConversationID)
		}
		_, _ = fmt.Fprintf(stdout, "State: %s; conversation: %s; controller: %s; pause: %s; turn: %s; attachment: %s\n", binding.BindingState, binding.ConversationState, binding.ControllerState, binding.PauseState, binding.TurnState, binding.AttachmentState)
		return ExitOK
	}
	if command.verb == "stop-task" && !canStopWorkerTask(binding) {
		return pluginUsageError(stderr, command.json, "stop-task is available only for a Codex worker while Pause is pausing")
	}
	if !command.yes {
		if command.verb == "stop-task" {
			_, _ = fmt.Fprintf(stdout, "Stop the current task for binding %s (revision %d, profile %s, pause %s)? The worker remains managed. [y/N] ", binding.BindingID, binding.Revision, binding.ProfileID, binding.PauseState)
		} else {
			_, _ = fmt.Fprintf(stdout, "%s binding %s (revision %d, profile %s, controller %s, pause %s)? [y/N] ", strings.ToUpper(command.verb[:1])+command.verb[1:], binding.BindingID, binding.Revision, binding.ProfileID, binding.ControllerState, binding.PauseState)
		}
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return pluginUsageError(stderr, false, "could not read confirmation")
		}
		if answer := strings.ToLower(strings.TrimSpace(line)); answer != "y" && answer != "yes" {
			return pluginUsageError(stderr, false, "worker action was not confirmed")
		}
	}
	arguments, err := workerMutationArguments(command.verb, binding, command.json)
	if err != nil {
		return pluginRuntimeError(stderr, command.json, "invalid_binding", "could not encode the inspected binding", command.verb+" worker", err)
	}
	return runService(arguments, reader, stdout, stderr)
}

func workerMutationArguments(verb string, binding workerBinding, jsonOutput bool) ([]string, error) {
	if binding.BindingID == "" || binding.Revision < 1 {
		return nil, errors.New("binding identity and revision are required")
	}
	operation := "controller.pause"
	if verb == "resume" {
		operation = "controller.acquire"
	} else if verb == "stop-task" {
		if !canStopWorkerTask(binding) {
			return nil, errors.New("stop-task is available only for a Codex worker while Pause is pausing")
		}
		operation = "controller.stop-task"
	} else if verb != "pause" {
		return nil, errors.New("unsupported worker mutation")
	}
	input, err := json.Marshal(map[string]any{"binding_id": binding.BindingID, "expected_revision": binding.Revision})
	if err != nil {
		return nil, err
	}
	arguments := []string{"invoke", "teamup.session-manager", operation, "--input", string(input), "--yes"}
	if jsonOutput {
		arguments = append(arguments, "--json")
	}
	return arguments, nil
}

func canStopWorkerTask(binding workerBinding) bool {
	return binding.AdapterID == "codex-app-server" && binding.PauseState == "pausing"
}

func stopTaskChoices(bindings []json.RawMessage, stderr io.Writer) ([]json.RawMessage, int) {
	choices := make([]json.RawMessage, 0)
	for _, raw := range bindings {
		var summary workerBindingSummary
		_ = json.Unmarshal(raw, &summary)
		result, binding, code := inspectWorkerBinding(summary.BindingID, false, stderr)
		if code != ExitOK {
			return nil, code
		}
		if canStopWorkerTask(binding) {
			choices = append(choices, result)
		}
	}
	return choices, ExitOK
}

func promptWorkerBinding(bindings []json.RawMessage, reader *bufio.Reader, output io.Writer) (string, error) {
	if len(bindings) == 0 {
		return "", errors.New("there are no managed worker bindings")
	}
	_, _ = fmt.Fprintln(output, "Choose a managed worker binding:")
	for index, raw := range bindings {
		var binding workerBindingSummary
		_ = json.Unmarshal(raw, &binding)
		_, _ = fmt.Fprintf(output, "  [%d] %s (profile %s; controller %s; pause %s; revision %d)\n", index+1, binding.BindingID, binding.ProfileID, binding.ControllerState, binding.PauseState, binding.Revision)
	}
	index, err := promptWorkerIndex(reader, output, len(bindings), "Binding")
	if err != nil {
		return "", err
	}
	var selected workerBindingSummary
	_ = json.Unmarshal(bindings[index], &selected)
	return selected.BindingID, nil
}

func listWorkerBindings(jsonOutput bool, stderr io.Writer) ([]json.RawMessage, int) {
	bindings := make([]json.RawMessage, 0)
	seen := map[string]bool{}
	seenCursors := map[string]bool{}
	cursor := ""
	for {
		input := map[string]any{"limit": 100}
		if cursor != "" {
			input["cursor"] = cursor
		}
		result, code := queryWorkerManager("worker.list", input, jsonOutput, stderr)
		if code != ExitOK {
			return nil, code
		}
		var page workerBindingPage
		if err := json.Unmarshal(result, &page); err != nil || page.Bindings == nil || page.NextCursor != nil && *page.NextCursor == "" {
			return nil, pluginRuntimeError(stderr, jsonOutput, "invalid_manager_result", "session manager returned an invalid binding list", "list workers", errors.New("invalid binding list"))
		}
		for _, raw := range page.Bindings {
			var binding workerBindingSummary
			if err := json.Unmarshal(raw, &binding); err != nil || binding.BindingID == "" || binding.Revision < 1 || seen[binding.BindingID] {
				return nil, pluginRuntimeError(stderr, jsonOutput, "invalid_manager_result", "session manager returned an invalid or duplicate binding", "list workers", errors.New("invalid binding summary"))
			}
			seen[binding.BindingID] = true
			bindings = append(bindings, raw)
		}
		if page.NextCursor == nil {
			return bindings, ExitOK
		}
		if seenCursors[*page.NextCursor] {
			break
		}
		seenCursors[*page.NextCursor] = true
		cursor = *page.NextCursor
	}
	return nil, pluginRuntimeError(stderr, jsonOutput, "invalid_manager_result", "session manager returned a cyclic binding list", "list workers", errors.New("binding pagination did not finish"))
}

func inspectWorkerBinding(bindingID string, jsonOutput bool, stderr io.Writer) (json.RawMessage, workerBinding, int) {
	result, code := queryWorkerManager("worker.inspect", map[string]any{"binding_id": bindingID}, jsonOutput, stderr)
	if code != ExitOK {
		return nil, workerBinding{}, code
	}
	var binding workerBinding
	if err := json.Unmarshal(result, &binding); err != nil || binding.BindingID != bindingID || binding.Revision < 1 || binding.BindingState == "" {
		return nil, workerBinding{}, pluginRuntimeError(stderr, jsonOutput, "invalid_manager_result", "session manager returned an invalid inspected binding", "inspect worker", errors.New("invalid binding identity or revision"))
	}
	return result, binding, ExitOK
}

func queryWorkerManager(operation string, input any, jsonOutput bool, stderr io.Writer) (json.RawMessage, int) {
	encoded, err := json.Marshal(input)
	if err != nil {
		return nil, pluginRuntimeError(stderr, jsonOutput, "invalid_input", "could not encode worker query", "query workers", err)
	}
	var output bytes.Buffer
	code := runService([]string{"invoke", "teamup.session-manager", operation, "--input", string(encoded), "--json"}, strings.NewReader(""), &output, stderr)
	if code != ExitOK {
		return nil, code
	}
	var envelope struct {
		Command struct {
			State  string          `json:"state"`
			Result json.RawMessage `json:"result"`
		} `json:"command"`
	}
	if err := json.Unmarshal(output.Bytes(), &envelope); err != nil || envelope.Command.State != "succeeded" || len(envelope.Command.Result) == 0 || string(envelope.Command.Result) == "null" {
		return nil, pluginRuntimeError(stderr, jsonOutput, "invalid_manager_result", "session manager returned an invalid worker query result", "query workers", errors.New("invalid service command result"))
	}
	return envelope.Command.Result, ExitOK
}

func runWorker(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	command, err := parseWorkerCommand(args)
	if err != nil {
		return pluginUsageError(stderr, hasJSONFlag(args), err.Error())
	}
	if command.verb == "list" || command.verb == "show" || command.verb == "pause" || command.verb == "resume" || command.verb == "stop-task" {
		return runWorkerBindingCommand(command, stdin, stdout, stderr)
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
	usage := "usage: teamup worker list [--json] | show [BINDING] [--json] | pause|resume|stop-task [BINDING] [--yes] [--json] | options [--harness ID] [--json] | spawn [--harness ID] [--model ID] [--effort ID] [--profile ID] [--yes] [--json] | enroll [--harness ID] [--native-id ID] [--model ID] [--effort ID] [--profile ID] [--yes] [--json]"
	if len(args) == 0 {
		return workerCommand{}, errors.New(usage)
	}
	command := workerCommand{verb: args[0]}
	if command.verb != "options" && command.verb != "spawn" && command.verb != "enroll" && command.verb != "list" && command.verb != "show" && command.verb != "pause" && command.verb != "resume" && command.verb != "stop-task" {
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
			if (command.verb == "show" || command.verb == "pause" || command.verb == "resume" || command.verb == "stop-task") && command.bindingID == "" && !strings.HasPrefix(flag, "-") {
				command.bindingID = flag
				continue
			}
			return workerCommand{}, errors.New(usage)
		}
	}
	if command.verb == "options" && (command.model != "" || command.effort != "" || command.profile != "" || command.nativeID != "" || command.yes) {
		return workerCommand{}, errors.New(usage)
	}
	if command.verb == "spawn" && command.nativeID != "" {
		return workerCommand{}, errors.New(usage)
	}
	if command.verb == "list" || command.verb == "show" || command.verb == "pause" || command.verb == "resume" || command.verb == "stop-task" {
		if command.harness != "" || command.model != "" || command.effort != "" || command.profile != "" || command.nativeID != "" || (command.verb == "list" || command.verb == "show") && command.yes {
			return workerCommand{}, errors.New(usage)
		}
	}
	for _, value := range []string{command.harness, command.model, command.effort, command.profile, command.nativeID, command.bindingID} {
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
