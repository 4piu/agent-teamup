package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type serviceRoundTripFunc func(*http.Request) (*http.Response, error)

func (function serviceRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}

func TestParseServiceCommands(t *testing.T) {
	operations, err := parseService([]string{"operations", "svc_00000000000000000000000000", "--json"})
	if err != nil || operations.command != "operations" || !operations.json {
		t.Fatalf("operations = %#v, %v", operations, err)
	}
	invoke, err := parseService([]string{"invoke", "svc_00000000000000000000000000", "echo", "--input", `{"value":"hi"}`, "--idempotency-key", "fixed-key", "--correlation-id", "task-1", "--yes", "--json"})
	if err != nil || invoke.operationID != "echo" || invoke.idempotencyKey != "fixed-key" || !invoke.yes || !invoke.json {
		t.Fatalf("invoke = %#v, %v", invoke, err)
	}
	for _, arguments := range [][]string{
		{}, {"operations"}, {"operations", "service", "--input", `{}`},
		{"invoke", "service"}, {"invoke", "service", "echo", "--input", `[]`},
		{"invoke", "service", "echo", "--input", `{} trailing`},
		{"invoke", "service", "echo", "--idempotency-key", "bad key"},
	} {
		if _, err := parseService(arguments); err == nil {
			t.Fatalf("invalid service arguments accepted: %v", arguments)
		}
	}
}

func TestSelectAndWriteServiceOperation(t *testing.T) {
	service := map[string]any{
		"service_id": "svc_00000000000000000000000000", "availability": "ready",
		"operations": []any{map[string]any{
			"id": "echo", "version": float64(1), "destructive": false, "description": "Echo input.",
			"allowed_callers": []any{"operator"}, "input_schema": map[string]any{"type": "object"},
			"result_schema": map[string]any{"type": "object"},
		}},
	}
	operation, err := selectServiceOperation(service, "echo")
	if err != nil || operation["id"] != "echo" {
		t.Fatalf("operation = %#v, %v", operation, err)
	}
	if _, err := selectServiceOperation(service, "missing"); err == nil {
		t.Fatal("missing operation was accepted")
	}
	malformed := map[string]any{}
	for key, value := range service["operations"].([]any)[0].(map[string]any) {
		malformed[key] = value
	}
	delete(malformed, "destructive")
	if _, err := selectServiceOperation(map[string]any{"operations": []any{malformed}}, "echo"); err == nil {
		t.Fatal("operation without destructive flag was accepted")
	}
	var output bytes.Buffer
	if err := writeServiceOperations(&output, serviceOptions{}, service); err != nil || !strings.Contains(output.String(), "echo\tv1") {
		t.Fatalf("human output=%q err=%v", output.String(), err)
	}
	output.Reset()
	if err := writeServiceOperations(&output, serviceOptions{json: true}, service); err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(output.Bytes(), &document); err != nil || document["operation"] != "service.operations" {
		t.Fatalf("JSON = %#v, %v", document, err)
	}
}

func TestDestructiveServiceConfirmation(t *testing.T) {
	for _, test := range []struct {
		input string
		want  bool
	}{{"yes\n", true}, {"Y\n", true}, {"no\n", false}, {"", false}} {
		var output bytes.Buffer
		if got := confirmServiceInvocation(strings.NewReader(test.input), &output, "service", "destroy"); got != test.want || !strings.Contains(output.String(), "destructive") {
			t.Fatalf("input=%q got=%t output=%q", test.input, got, output.String())
		}
	}
}

func TestServiceInvocationTransportRetryReusesOneRequest(t *testing.T) {
	attempts := 0
	client := &chatAPIClient{http: &http.Client{Transport: serviceRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		attempts++
		if request.Header.Get("Idempotency-Key") != "fixed-key" {
			t.Fatalf("idempotency key = %q", request.Header.Get("Idempotency-Key"))
		}
		body, err := io.ReadAll(request.Body)
		if err != nil || !bytes.Contains(body, []byte(`"operation_id":"echo"`)) {
			t.Fatalf("request body=%s err=%v", body, err)
		}
		if attempts == 1 {
			return nil, errLocalAPITransport
		}
		return serviceHTTPResponse(http.StatusCreated, `{"command":{"command_id":"cmd_00000000000000000000000000","state":"accepted"}}`), nil
	})}}
	command, key, err := invokeServiceCommand(context.Background(), client, "operator-handle", serviceOptions{
		serviceID: "svc_00000000000000000000000000", operationID: "echo",
		input: json.RawMessage(`{"value":"hello"}`), idempotencyKey: "fixed-key",
	}, map[string]any{"version": float64(1)})
	if err != nil || attempts != 2 || key != "fixed-key" || command["state"] != "accepted" {
		t.Fatalf("command=%#v key=%q attempts=%d err=%v", command, key, attempts, err)
	}
}

func TestServiceInvocationTransportExhaustionPreservesRecoveryKey(t *testing.T) {
	client := &chatAPIClient{http: &http.Client{Transport: serviceRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errLocalAPITransport
	})}}
	_, key, err := invokeServiceCommand(context.Background(), client, "operator-handle", serviceOptions{
		serviceID: "svc_00000000000000000000000000", operationID: "echo",
		input: json.RawMessage(`{}`), idempotencyKey: "recovery-key",
	}, map[string]any{"version": float64(1)})
	var recovery *serviceInvocationRecoveryError
	if !errors.As(err, &recovery) || key != "recovery-key" || recovery.idempotencyKey != key || recovery.admissionObserved {
		t.Fatalf("key=%q recovery=%#v err=%v", key, recovery, err)
	}
	var output bytes.Buffer
	writeServiceRecoveryDiagnostic(&output, true, recovery)
	if !strings.Contains(output.String(), `"result_not_observed"`) || !strings.Contains(output.String(), key) {
		t.Fatalf("recovery JSON=%q", output.String())
	}
}

func TestWaitServiceCommandReportsTerminalStateWithoutResubmission(t *testing.T) {
	gets := 0
	client := &chatAPIClient{http: &http.Client{Transport: serviceRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		gets++
		if request.Method != http.MethodGet || !strings.Contains(request.URL.Path, "/v1/service-commands/cmd_") {
			t.Fatalf("unexpected poll: %s %s", request.Method, request.URL.Path)
		}
		return serviceHTTPResponse(http.StatusOK, `{"command":{"command_id":"cmd_00000000000000000000000000","state":"failed","terminal_code":"fixture","terminal_summary":"definite failure"}}`), nil
	})}}
	var stdout, stderr bytes.Buffer
	err := waitServiceCommand(context.Background(), client, "operator-handle", serviceOptions{}, map[string]any{
		"command_id": "cmd_00000000000000000000000000", "state": "accepted",
	}, "fixed-key", &stdout, &stderr)
	var outcome *serviceCommandOutcomeError
	if !errors.As(err, &outcome) || outcome.state != "failed" || gets != 1 ||
		!strings.Contains(stdout.String(), "definite failure") ||
		!strings.Contains(stderr.String(), "accepted") || !strings.Contains(stderr.String(), "failed") {
		t.Fatalf("err=%v gets=%d stdout=%q stderr=%q", err, gets, stdout.String(), stderr.String())
	}
}

func TestWaitServiceCommandInterruptionPreservesKnownCommand(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := waitServiceCommand(ctx, &chatAPIClient{}, "operator-handle", serviceOptions{}, map[string]any{
		"command_id": "cmd_00000000000000000000000000", "state": "dispatched",
	}, "recovery-key", io.Discard, io.Discard)
	var recovery *serviceInvocationRecoveryError
	if !errors.As(err, &recovery) || recovery.commandID == "" || recovery.lastState != "dispatched" ||
		recovery.idempotencyKey != "recovery-key" || !recovery.admissionObserved {
		t.Fatalf("recovery=%#v err=%v", recovery, err)
	}
}

func TestServiceTerminalExitCategories(t *testing.T) {
	for state, want := range map[string]int{
		"failed": ExitOperationFailed, "outcome_unknown": ExitOutcomeUnknown, "cancelled": ExitNotFoundConflict,
	} {
		got := serviceOutcomeExitCode(state)
		if got != want {
			t.Fatalf("state %s exit=%d want=%d", state, got, want)
		}
	}
}

func serviceHTTPResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)),
	}
}
