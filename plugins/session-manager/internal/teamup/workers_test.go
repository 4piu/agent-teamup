package teamup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

const workerTestMember = "mem_0123456789abcdefghjkmnpqrs"
const workerTestCommand = "cmd_0123456789abcdefghjkmnpqrs"

func workerClient(t *testing.T, transport roundTripFunc) *Client {
	t.Helper()
	doc, err := DecodeBootstrap(strings.NewReader(bootstrapJSON(t)))
	if err != nil {
		t.Fatal(err)
	}
	return &Client{document: doc, http: &http.Client{Transport: transport}}
}

// Replay uses the persisted bytes, including whitespace and field order.
// The transport does not re-encode a report or generate an idempotency key.
func TestPutWorkerReportExactReplay(t *testing.T) {
	body := json.RawMessage(`{ "adapter":"claude-stream-json", "state":"starting", "sub_state":null, "reason":null, "model":null, "effort":null, "context":null, "autocompact":null, "limits":[],"resumes_at":null, "reason_detail":null,"recovering_since":null, "app_process":null,"background_tasks":0, "rebind":{"command_id":"` + workerTestCommand + `","subject":{"namespace":"claude","value":"new"}} }`)
	validateWorkerWire(t, "WorkerReport", body)
	count := 0
	client := workerClient(t, func(req *http.Request) (*http.Response, error) {
		count++
		if req.Method != http.MethodPut || req.URL.RequestURI() != "/v1/hosts/self/workers/"+workerTestMember {
			t.Fatalf("request = %s %s", req.Method, req.URL)
		}
		got, err := io.ReadAll(req.Body)
		if err != nil || !bytes.Equal(got, body) {
			t.Fatalf("report changed: %s (%v)", got, err)
		}
		if req.Header.Get("Idempotency-Key") != "" {
			t.Fatal("report invented an idempotency key")
		}
		return response(http.StatusNoContent, ""), nil
	})
	for range 2 {
		if err := client.PutWorkerReport(context.Background(), workerTestMember, body); err != nil {
			t.Fatal(err)
		}
	}
	if count != 2 {
		t.Fatalf("requests = %d", count)
	}
}

func TestWorkerClientPendingCapabilityAndResult(t *testing.T) {
	steps := 0
	client := workerClient(t, func(req *http.Request) (*http.Response, error) {
		steps++
		if req.Header.Get("Authorization") != "TeamupSession opaque-secret" || req.Header.Get(intentHeader) != intentPassive {
			t.Fatal("missing bootstrap authentication/passive intent")
		}
		switch steps {
		case 1:
			if req.Method != http.MethodGet || req.URL.RequestURI() != "/v1/hosts/self/commands?state=pending" {
				t.Fatalf("pending request = %s %s", req.Method, req.URL)
			}
			return response(http.StatusOK, `{"items":[{"command_id":"`+workerTestCommand+`","member_id":"`+workerTestMember+`","kind":"clear","args":{},"created_at":"2026-10-29T07:00:00Z"}]}`), nil
		case 2:
			if req.Method != http.MethodPut || req.URL.Path != "/v1/hosts/self" {
				t.Fatalf("capability request = %s %s", req.Method, req.URL)
			}
			data, _ := io.ReadAll(req.Body)
			validateWorkerWire(t, "CapabilityReport", data)
			return response(http.StatusNoContent, ""), nil
		case 3:
			if req.Method != http.MethodPost || req.URL.Path != "/v1/hosts/self/commands/"+workerTestCommand+":result" {
				t.Fatalf("result request = %s %s", req.Method, req.URL)
			}
			data, _ := io.ReadAll(req.Body)
			validateWorkerWire(t, "CommandResult", data)
			var got WorkerCommandResult
			if err := json.Unmarshal(data, &got); err != nil || got.Outcome != "done" || got.Text != "" || !bytes.Equal(got.Result, json.RawMessage(`{"type":"remove","conversation":"kept"}`)) {
				t.Fatalf("result = %s (%v)", data, err)
			}
			return response(http.StatusNoContent, ""), nil
		}
		t.Fatalf("unexpected request %d", steps)
		return nil, nil
	})
	ctx := context.Background()
	commands, err := client.ListPendingHostCommands(ctx)
	if err != nil || len(commands) != 1 || commands[0].ID != workerTestCommand || commands[0].MemberID != workerTestMember || commands[0].Kind != "clear" || string(commands[0].Args) != "{}" {
		t.Fatalf("commands=%+v error=%v", commands, err)
	}
	capabilities := HostCapabilityReport{DefaultFolder: "/fixture", Adapters: []AdapterCapabilities{{Available: true, Adapter: "claude-stream-json", Models: []WorkerModelChoice{{Model: "opus", Efforts: []string{"high"}}}, RemoveOptions: []string{"keep"}, Candidates: []WorkerCandidate{}}}}
	if err := client.PutHostReport(ctx, capabilities); err != nil {
		t.Fatal(err)
	}
	if err := client.PostCommandResult(ctx, workerTestCommand, WorkerCommandResult{Outcome: "done", Result: json.RawMessage(`{"type":"remove","conversation":"kept"}`)}); err != nil {
		t.Fatal(err)
	}
	if steps != 3 {
		t.Fatalf("requests = %d", steps)
	}
}

// The worker must distinguish a definite refusal from an unknown answer.
func TestWorkerClientPreservesRefusalsAndUnknownOutcomes(t *testing.T) {
	body, err := json.Marshal(WorkerReport{Adapter: "claude-stream-json", State: "starting", Limits: []RuntimeLimitWindow{}})
	if err != nil {
		t.Fatal(err)
	}
	validateWorkerWire(t, "WorkerReport", body)
	for _, row := range []struct {
		name       string
		status     int
		code, body string
		transport  error
	}{
		{"conflict", 409, "subject_conflict", `{"error":{"code":"subject_conflict","message":"This worker is already on another conversation."}}`, nil},
		{"invalid rebind", 409, "rebind_invalid", `{"error":{"code":"rebind_invalid","message":"That command can't change this worker's conversation."}}`, nil},
		{"room unavailable", 503, "", `{}`, nil},
		{"lost answer", 0, "", "", errors.New("answer lost")},
	} {
		t.Run(row.name, func(t *testing.T) {
			calls := 0
			client := workerClient(t, func(*http.Request) (*http.Response, error) {
				calls++
				if row.transport != nil {
					return nil, row.transport
				}
				return response(row.status, row.body), nil
			})
			err := client.PutWorkerReport(context.Background(), workerTestMember, body)
			var refusal *ResponseError
			if row.transport != nil {
				if !errors.Is(err, row.transport) || errors.As(err, &refusal) {
					t.Fatalf("transport error=%v", err)
				}
			} else if !errors.As(err, &refusal) || refusal.Status != row.status || refusal.Code != row.code {
				t.Fatalf("error=%v refusal=%+v", err, refusal)
			}
			if calls != 1 {
				t.Fatalf("client retried %d times", calls)
			}
		})
	}
}

func TestFailedTurnReportWireSchemaForEveryAdapter(t *testing.T) {
	for _, adapterID := range []string{"antigravity-acp", "claude-stream-json", "codex-app-server", "copilot-acp", "opencode-service"} {
		t.Run(adapterID, func(t *testing.T) {
			report := WorkerReport{
				Adapter: adapterID, State: "running", SubState: new("idle"),
				Reason: new("The app's last turn failed."), ReasonDetail: new("error text\nfrom the app"),
				Limits: []RuntimeLimitWindow{},
			}
			data, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			validateWorkerWire(t, "WorkerReport", data)
		})
	}
}

func TestWorkerReportWireSchema(t *testing.T) {
	for _, state := range []string{"starting", "running", "recovering", "limited", "stopped", "needs_you"} {
		report := WorkerReport{Adapter: "claude-stream-json", State: state, Limits: []RuntimeLimitWindow{}}
		if state == "running" {
			value := "idle"
			report.SubState = &value
			report.BackgroundTasks = 2
			report.AppProcess = &localruntime.ProcessIdentity{PID: 123, Started: 456}
		}
		if state == "needs_you" {
			text := "Sign in to Claude Code on this machine, then press Start."
			report.Reason = &text
		}
		if state == "limited" {
			at := "2026-11-06T07:00:00Z"
			report.ResumesAt = &at
		}
		if state == "recovering" {
			since := "2026-10-29T07:00:00Z"
			report.RecoveringSince = &since
		}
		data, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		validateWorkerWire(t, "WorkerReport", data)
		var fields map[string]any
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		keys := []string{"adapter", "state", "sub_state", "reason", "reason_detail", "model", "effort", "context", "autocompact", "limits", "resumes_at", "recovering_since", "background_tasks", "app_process"}
		if len(fields) != len(keys) {
			t.Fatalf("fields=%v", fields)
		}
		for _, key := range keys {
			if _, ok := fields[key]; !ok {
				t.Fatalf("missing %s", key)
			}
		}
		if state == "running" {
			if !reflect.DeepEqual(fields["app_process"], map[string]any{"pid": float64(123), "started": "456"}) {
				t.Fatal(fields["app_process"])
			}
		} else if fields["app_process"] != nil {
			t.Fatal(fields["app_process"])
		}
		if !reflect.DeepEqual(fields["limits"], []any{}) {
			t.Fatalf("limits=%v", fields["limits"])
		}
	}
}

func validateWorkerWire(t *testing.T, name string, data []byte) {
	t.Helper()
	encoded, err := os.ReadFile("testdata/worker_report.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(encoded, &schema); err != nil {
		t.Fatal(err)
	}
	schema.Ref = "#/$defs/" + name
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	if err := resolved.Validate(value); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, data)
	}
}
