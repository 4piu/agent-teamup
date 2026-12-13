package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

const serviceCommandPollInterval = 100 * time.Millisecond

type serviceOptions struct {
	command        string
	serviceID      string
	operationID    string
	input          json.RawMessage
	idempotencyKey string
	correlationID  string
	json           bool
	yes            bool
}

func runService(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	options, err := parseService(args)
	if err != nil {
		return pluginUsageError(stderr, hasJSONFlag(args), err.Error())
	}
	if options.command == "invoke" {
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
	}
	if err := runServiceWithClient(ctx, options, stdin, stdout, stderr); err != nil {
		var outcomeErr *serviceCommandOutcomeError
		if errors.As(err, &outcomeErr) {
			return serviceOutcomeExitCode(outcomeErr.state)
		}
		var recoveryErr *serviceInvocationRecoveryError
		if errors.As(err, &recoveryErr) {
			writeServiceRecoveryDiagnostic(stderr, options.json, recoveryErr)
			return ExitOutcomeUnknown
		}
		code, message := "command_failed", err.Error()
		if errors.Is(err, context.Canceled) {
			code, message = "interrupted", "service command invocation was interrupted before admission was observed"
		}
		var apiErr *cliAPIError
		if errors.As(err, &apiErr) {
			code, message = apiErr.Code, apiErr.Message
		}
		pluginRuntimeError(stderr, options.json, code, message, options.command+" service", err)
		return serviceFailureExitCode(err)
	}
	return ExitOK
}

func parseService(args []string) (serviceOptions, error) {
	usage := "usage: teamup service operations <service> [--json] | invoke <service> <operation-id> [--input JSON] [--idempotency-key KEY] [--correlation-id ID] [--yes] [--json]"
	if len(args) == 0 {
		return serviceOptions{}, errors.New(usage)
	}
	options := serviceOptions{command: args[0], input: json.RawMessage(`{}`)}
	positionals := []string{}
	seen := map[string]bool{}
	for index := 1; index < len(args); index++ {
		argument := args[index]
		switch argument {
		case "--json", "--yes":
			if seen[argument] {
				return serviceOptions{}, fmt.Errorf("%s was specified more than once", argument)
			}
			seen[argument] = true
			options.json = options.json || argument == "--json"
			options.yes = options.yes || argument == "--yes"
		case "--input", "--idempotency-key", "--correlation-id":
			if seen[argument] || index+1 == len(args) {
				return serviceOptions{}, fmt.Errorf("%s requires one value", argument)
			}
			seen[argument] = true
			index++
			switch argument {
			case "--input":
				options.input = json.RawMessage(args[index])
			case "--idempotency-key":
				options.idempotencyKey = args[index]
			case "--correlation-id":
				options.correlationID = args[index]
			}
		default:
			if strings.HasPrefix(argument, "--") {
				return serviceOptions{}, errors.New(usage)
			}
			positionals = append(positionals, argument)
		}
	}
	switch options.command {
	case "operations":
		if len(positionals) != 1 || seen["--input"] || seen["--idempotency-key"] || seen["--correlation-id"] || options.yes {
			return serviceOptions{}, errors.New(usage)
		}
		options.serviceID = positionals[0]
	case "invoke":
		if len(positionals) != 2 {
			return serviceOptions{}, errors.New(usage)
		}
		options.serviceID, options.operationID = positionals[0], positionals[1]
		if options.idempotencyKey != "" && !validCLIIdempotencyKey(options.idempotencyKey) {
			return serviceOptions{}, errors.New("invalid --idempotency-key")
		}
		if len(options.correlationID) > plugins.MaxServiceCommandCorrelationBytes {
			return serviceOptions{}, errors.New("--correlation-id is too long")
		}
		if err := validateServiceInput(options.input); err != nil {
			return serviceOptions{}, err
		}
	default:
		return serviceOptions{}, errors.New(usage)
	}
	return options, nil
}

func validateServiceInput(input json.RawMessage) error {
	if len(input) == 0 || len(input) > plugins.MaxServiceCommandRequestBytes {
		return errors.New("--input must be a bounded JSON object")
	}
	var object map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(input)))
	decoder.UseNumber()
	if err := decoder.Decode(&object); err != nil || object == nil {
		return errors.New("--input must be a JSON object")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("--input must contain exactly one JSON object")
	}
	return nil
}

func runServiceWithClient(ctx context.Context, options serviceOptions, stdin io.Reader, stdout, stderr io.Writer) error {
	// Listing operations only reads: it never starts the server or counts as
	// use. Invoking one is a use.
	acquire := ensureChatClient
	if options.command == "operations" {
		acquire = probeChatClient
	}
	client, err := acquire(ctx)
	if err != nil {
		return err
	}
	defer client.close()
	session, err := client.bootstrap(ctx, options.command == "invoke")
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), chatRequestTimeout)
		defer cancel()
		_ = client.closeSession(closeCtx, session)
	}()

	service, err := resolveServiceDocument(ctx, client, session.Handle, options.serviceID)
	if err != nil {
		return err
	}
	if options.command == "operations" {
		return writeServiceOperations(stdout, options, service)
	}
	operation, err := selectServiceOperation(service, options.operationID)
	if err != nil {
		return err
	}
	if destructive, _ := operation["destructive"].(bool); destructive && !options.yes {
		if options.json {
			return errors.New("destructive service operation requires --yes with --json")
		}
		if !confirmServiceInvocation(stdin, stdout, options.serviceID, options.operationID) {
			return errors.New("service invocation was not confirmed")
		}
	}
	serviceID, ok := service["service_id"].(string)
	if !ok || serviceID == "" {
		return errors.New("local API returned invalid service identity")
	}
	options.serviceID = serviceID
	command, key, err := invokeServiceCommand(ctx, client, session.Handle, options, operation)
	if err != nil {
		return err
	}
	return waitServiceCommand(ctx, client, session.Handle, options, command, key, stdout, stderr)
}

func resolveServiceDocument(ctx context.Context, client *chatAPIClient, handle, selector string) (map[string]any, error) {
	response, err := client.getObject(ctx, "/v1/services", handle)
	if err != nil {
		return nil, err
	}
	values, ok := response["services"].([]any)
	if !ok {
		return nil, errors.New("local API returned invalid service list JSON")
	}
	var pluginMatch map[string]any
	for _, value := range values {
		service, valid := value.(map[string]any)
		if !valid {
			return nil, errors.New("local API returned invalid service list JSON")
		}
		if service["service_id"] == selector {
			return service, nil
		}
		if service["plugin_id"] == selector {
			pluginMatch = service
		}
	}
	if pluginMatch != nil {
		return pluginMatch, nil
	}
	return nil, &cliAPIError{Status: http.StatusNotFound, Code: "not_found", Message: "service was not found"}
}

func selectServiceOperation(service map[string]any, operationID string) (map[string]any, error) {
	operations, ok := service["operations"].([]any)
	if !ok {
		return nil, errors.New("local API returned invalid service operation catalog")
	}
	for _, value := range operations {
		operation, valid := value.(map[string]any)
		if valid && operation["id"] == operationID {
			if err := validateServiceOperation(operation); err != nil {
				return nil, err
			}
			return operation, nil
		}
	}
	return nil, &cliAPIError{Status: http.StatusNotFound, Code: "not_found", Message: "service operation was not found"}
}

func validateServiceOperation(operation map[string]any) error {
	id, valid := operation["id"].(string)
	if !valid || id == "" {
		return errors.New("local API returned invalid service operation identity")
	}
	version, valid := numberInt64(operation["version"])
	if !valid || version < 1 {
		return errors.New("local API returned invalid service operation version")
	}
	if _, valid := operation["destructive"].(bool); !valid {
		return errors.New("local API returned invalid service operation destructive flag")
	}
	if _, valid := operation["description"].(string); !valid {
		return errors.New("local API returned invalid service operation description")
	}
	callers, valid := operation["allowed_callers"].([]any)
	if !valid || len(callers) == 0 {
		return errors.New("local API returned invalid service operation callers")
	}
	for _, caller := range callers {
		if caller != "operator" && caller != "agent" && caller != "coordinator" {
			return errors.New("local API returned invalid service operation caller")
		}
	}
	for _, field := range []string{"input_schema", "result_schema"} {
		if schema, valid := operation[field].(map[string]any); !valid || schema == nil {
			return fmt.Errorf("local API returned invalid service operation %s", field)
		}
	}
	return nil
}

func confirmServiceInvocation(input io.Reader, output io.Writer, serviceID, operationID string) bool {
	_, _ = fmt.Fprintf(output, "Operation %s on %s is destructive. Continue? [y/N] ", operationID, serviceID)
	line, err := bufio.NewReader(input).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	default:
		return false
	}
}

func invokeServiceCommand(
	ctx context.Context,
	client *chatAPIClient,
	handle string,
	options serviceOptions,
	operation map[string]any,
) (map[string]any, string, error) {
	version, _ := numberInt64(operation["version"])
	key := options.idempotencyKey
	var err error
	if key == "" {
		key, err = newCLIIdempotencyKey()
		if err != nil {
			return nil, "", errors.New("could not generate a retry key")
		}
	}
	body := map[string]any{
		"operation_id": options.operationID, "operation_version": version,
		"arguments": json.RawMessage(options.input),
	}
	if options.correlationID != "" {
		body["correlation_id"] = options.correlationID
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, "", errors.New("could not encode service invocation")
	}
	var data []byte
	for attempt := 0; attempt < 2; attempt++ {
		data, _, err = client.request(ctx, http.MethodPost,
			"/v1/services/"+url.PathEscape(options.serviceID)+"/commands", encoded, handle,
			map[string]string{"Idempotency-Key": key})
		if !errors.Is(err, errLocalAPITransport) {
			break
		}
	}
	if err != nil {
		var apiErr *cliAPIError
		if errors.As(err, &apiErr) {
			return nil, key, err
		}
		return nil, key, newServiceRecoveryError(err, key, "", "", false)
	}
	var response map[string]any
	if err := decodeJSONObject(data, &response); err != nil {
		return nil, key, newServiceRecoveryError(errors.New("local API returned invalid service command JSON"), key, "", "", true)
	}
	command, ok := response["command"].(map[string]any)
	if !ok {
		return nil, key, newServiceRecoveryError(errors.New("local API returned invalid service command JSON"), key, "", "", true)
	}
	return command, key, nil
}

func waitServiceCommand(
	ctx context.Context,
	client *chatAPIClient,
	handle string,
	options serviceOptions,
	command map[string]any,
	key string,
	stdout, stderr io.Writer,
) error {
	commandID, ok := command["command_id"].(string)
	if !ok || commandID == "" {
		return newServiceRecoveryError(errors.New("local API returned invalid service command identity"), key, "", stringValue(command["state"]), true)
	}
	lastState := ""
	for {
		state, _ := command["state"].(string)
		if state == "" {
			return newServiceRecoveryError(errors.New("local API returned invalid service command state"), key, commandID, "", true)
		}
		if !options.json && state != lastState {
			_, _ = fmt.Fprintf(stderr, "Service command %s: %s\n", commandID, state)
			lastState = state
		}
		switch state {
		case string(plugins.ServiceCommandSucceeded), string(plugins.ServiceCommandFailed),
			string(plugins.ServiceCommandOutcomeUnknown):
			if err := writeServiceCommandResult(stdout, options, command, key); err != nil {
				return err
			}
			if state != string(plugins.ServiceCommandSucceeded) {
				return &serviceCommandOutcomeError{state: state}
			}
			return nil
		case string(plugins.ServiceCommandAccepted), string(plugins.ServiceCommandDispatched):
		default:
			return newServiceRecoveryError(errors.New("local API returned unknown service command state"), key, commandID, state, true)
		}
		timer := time.NewTimer(serviceCommandPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return newServiceRecoveryError(ctx.Err(), key, commandID, state, true)
		case <-timer.C:
		}
		response, err := client.getObject(ctx, "/v1/service-commands/"+url.PathEscape(commandID), handle)
		if err != nil {
			return newServiceRecoveryError(err, key, commandID, state, true)
		}
		command, ok = response["command"].(map[string]any)
		if !ok {
			return newServiceRecoveryError(errors.New("local API returned invalid service command JSON"), key, commandID, state, true)
		}
	}
}

type serviceCommandOutcomeError struct{ state string }

func (err *serviceCommandOutcomeError) Error() string {
	return "service command ended in state " + err.state
}

type serviceInvocationRecoveryError struct {
	cause             error
	idempotencyKey    string
	commandID         string
	lastState         string
	admissionObserved bool
}

func newServiceRecoveryError(cause error, key, commandID, state string, admitted bool) error {
	return &serviceInvocationRecoveryError{
		cause: cause, idempotencyKey: key, commandID: commandID,
		lastState: state, admissionObserved: admitted,
	}
}

func (err *serviceInvocationRecoveryError) Error() string {
	return "service command result was not observed: " + err.cause.Error()
}

func (err *serviceInvocationRecoveryError) Unwrap() error { return err.cause }

func writeServiceRecoveryDiagnostic(output io.Writer, jsonOutput bool, recovery *serviceInvocationRecoveryError) {
	message := "service command result was not observed; retry only the identical invocation with the same retry key"
	if jsonOutput {
		details := map[string]any{
			"idempotency_key": recovery.idempotencyKey, "admission_observed": recovery.admissionObserved,
		}
		if recovery.commandID != "" {
			details["command_id"] = recovery.commandID
		}
		if recovery.lastState != "" {
			details["last_state"] = recovery.lastState
		}
		_ = json.NewEncoder(output).Encode(map[string]any{"error": map[string]any{
			"code": "result_not_observed", "message": message, "details": details,
		}})
		return
	}
	_, _ = fmt.Fprintf(output, "teamup: %s\nRetry key: %s\n", message, recovery.idempotencyKey)
	if recovery.commandID != "" {
		_, _ = fmt.Fprintf(output, "Command: %s", recovery.commandID)
		if recovery.lastState != "" {
			_, _ = fmt.Fprintf(output, " (last observed state %s)", recovery.lastState)
		}
		_, _ = io.WriteString(output, "\n")
	}
}

func serviceFailureExitCode(err error) int {
	var journalErr *toolchain.PendingTurnOnFileError
	if errors.As(err, &journalErr) {
		return ExitFailure
	}
	var apiErr *cliAPIError
	if !errors.As(err, &apiErr) {
		return ExitFailure
	}
	switch apiErr.Status {
	case http.StatusNotFound, http.StatusConflict:
		return ExitNotFoundConflict
	case http.StatusServiceUnavailable:
		return ExitUnavailable
	case http.StatusUnauthorized, http.StatusForbidden:
		return ExitForbidden
	default:
		return ExitFailure
	}
}

func serviceOutcomeExitCode(state string) int {
	switch state {
	case string(plugins.ServiceCommandFailed):
		return ExitOperationFailed
	case string(plugins.ServiceCommandOutcomeUnknown):
		return ExitOutcomeUnknown
	default:
		return ExitNotFoundConflict
	}
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}

func writeServiceOperations(output io.Writer, options serviceOptions, service map[string]any) error {
	if options.json {
		return json.NewEncoder(output).Encode(map[string]any{
			"schema_version": 1, "operation": "service.operations", "outcome": "succeeded", "service": service,
		})
	}
	operations, _ := service["operations"].([]any)
	if len(operations) == 0 {
		_, err := fmt.Fprintf(output, "Service %v has no currently advertised operations (availability %v).\n", service["service_id"], service["availability"])
		return err
	}
	for _, value := range operations {
		operation, _ := value.(map[string]any)
		if err := validateServiceOperation(operation); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(output, "%v\tv%v\tdestructive=%v\t%v\n", operation["id"], operation["version"], operation["destructive"], operation["description"])
	}
	return nil
}

func writeServiceCommandResult(output io.Writer, options serviceOptions, command map[string]any, key string) error {
	if options.json {
		return json.NewEncoder(output).Encode(map[string]any{
			"schema_version": 1, "operation": "service.invoke", "outcome": command["state"],
			"command": command, "idempotency_key": key,
		})
	}
	_, err := fmt.Fprintf(output, "Service command %v finished: %v", command["command_id"], command["state"])
	if code, ok := command["terminal_code"].(string); ok && code != "" {
		_, _ = fmt.Fprintf(output, " (%s", code)
		if summary, ok := command["terminal_summary"].(string); ok && summary != "" {
			_, _ = fmt.Fprintf(output, ": %s", summary)
		}
		_, _ = io.WriteString(output, ")")
	}
	if result, present := command["result"]; present {
		encoded, encodeErr := json.Marshal(result)
		if encodeErr != nil {
			return encodeErr
		}
		_, _ = fmt.Fprintf(output, "\nResult: %s", encoded)
	}
	_, _ = fmt.Fprintf(output, "\nRetry key: %s\n", key)
	return err
}
