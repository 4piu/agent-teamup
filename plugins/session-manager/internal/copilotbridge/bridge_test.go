package copilotbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const bridgeSessionID = "22222222-2222-4222-8222-222222222222"

func TestBridgeAuthenticationBindingToolAndEvidence(t *testing.T) {
	executable := fakeTeamup(t)
	frames := filepath.Join(t.TempDir(), "tool-frames")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bridge, err := Listen(ctx, Options{TeamupExecutable: executable, Directory: t.TempDir(), Environment: append(os.Environ(), "TEAMUP_BRIDGE_FIXTURE_DELIVERY=1", "TEAMUP_BRIDGE_FIXTURE_FRAMES="+frames)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer closeCancel()
		_ = bridge.Close(closeCtx)
	})

	configuration := bridge.MCPServer()
	response, err := http.Get(configuration.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("unauthorized status = %d", response.StatusCode)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "bridge-test", Version: "1"}, nil)
	httpClient := &http.Client{Transport: authTransport{token: configuration.Headers[0].Value}}
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: configuration.URL, HTTPClient: httpClient, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil || len(listed.Tools) != 21 {
		t.Fatalf("listed tools=%+v err=%v", listed, err)
	}
	assertToolSurface(t, listed.Tools, "status", "read_instructions", "room_snapshot", "history", "inbox", "message", "send", "leave", "create_channel", "update_channel", "set_instruction", "set_channel_agents", "archive_channel", "worker_conversation", "worker_message",
		"react_add", "react_remove", "reactions", "question_batch_submit", "question_batch_withdraw", "question_batches")
	for _, tool := range listed.Tools {
		if tool.Name == "read_instructions" {
			data, _ := json.Marshal(tool.InputSchema)
			var schema struct {
				Properties map[string]any
				Required   []string
			}
			if json.Unmarshal(data, &schema) != nil || schema.Properties["room"] == nil || schema.Properties["channel_id"] == nil {
				t.Fatalf("room policy schema missing: %s", data)
			}
			for _, name := range schema.Required {
				if name == "room" {
					t.Fatal("room selector is required")
				}
			}
		}
		if tool.Name == "reply" {
			t.Fatal("removed reply tool is listed")
		}
		if tool.Name == "send" {
			data, _ := json.Marshal(tool.InputSchema)
			var schema struct {
				Properties map[string]any
				Required   []string
			}
			if json.Unmarshal(data, &schema) != nil || schema.Properties["reply_to_message_id"] == nil || schema.Properties["reply_by"] == nil || schema.Properties["reply_within_ms"] == nil || schema.Properties["question_batch"] == nil || schema.Properties["mentions"] == nil {
				t.Fatalf("send schema missing optional reply target: %s", data)
			}
			for _, required := range schema.Required {
				if required == "reply_to_message_id" || required == "reply_by" || required == "reply_within_ms" || required == "attachment_paths" || required == "question_batch" || required == "mentions" {
					t.Fatalf("%s is required", required)
				}
			}
			// The SDK types a Go slice as ["null","array"].
			if paths, _ := schema.Properties["attachment_paths"].(map[string]any); paths == nil || !strings.Contains(fmt.Sprint(paths["type"]), "array") {
				t.Fatalf("send schema missing optional attachment_paths: %s", data)
			}
			// The server owns the priority set; the schema carries no enum.
			if priority, _ := schema.Properties["priority"].(map[string]any); priority == nil || priority["enum"] != nil {
				t.Fatalf("send schema validates priority locally: %s", data)
			}
			if within, _ := schema.Properties["reply_within_ms"].(map[string]any); within == nil || within["minimum"] != float64(1) {
				t.Fatalf("send schema reply_within_ms minimum is not 1: %s", data)
			}
			if !strings.Contains(tool.Description, "Returns when the server durably admits it") || !strings.Contains(tool.Description, "mail lands with the recipient's next batch") {
				t.Fatalf("send description is stale: %s", tool.Description)
			}
		}
		if tool.Name == "inbox" && !strings.Contains(tool.Description, "complete:true") {
			t.Fatalf("inbox description is stale: %s", tool.Description)
		}
	}
	unbound, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{}})
	if err != nil || unbound == nil || !unbound.IsError {
		t.Fatalf("unbound bridge result = %#v, %v", unbound, err)
	}
	controller := &fixturePromptController{sessionID: bridgeSessionID, called: make(chan string, 1)}
	if err = bridge.SetManagedContext(fixtureManagedContext("copilot")); err != nil {
		t.Fatal(err)
	}
	if err = bridge.Bind(bridgeSessionID, controller); err != nil {
		t.Fatal(err)
	}
	if err = bridge.Bind(bridgeSessionID, controller); err == nil {
		t.Fatal("bridge allowed a second bind")
	}
	if err = bridge.EnableDeliveries(); err != nil {
		t.Fatal(err)
	}
	select {
	case text := <-controller.called:
		if text != "fixture prompt" {
			t.Fatalf("delivered prompt = %q", text)
		}
	case <-time.After(time.Second):
		t.Fatal("private managed delivery was not forwarded to ACP")
	}
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Content) != 1 || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, bridgeSessionID) {
		t.Fatalf("tool result = %#v", result)
	}
	evidenceCtx, evidenceCancel := context.WithTimeout(context.Background(), time.Second)
	defer evidenceCancel()
	evidence, err := bridge.AwaitAttach(evidenceCtx)
	if err != nil || evidence.SessionID != bridgeSessionID || evidence.MemberID != "mem_fixture" {
		t.Fatalf("evidence = %#v, %v", evidence, err)
	}
	for _, target := range []string{"", "msg_parent", "asking"} {
		arguments := map[string]any{"idempotency_key": "bridge-send-" + target, "channel_id": "chn_global", "recipient_member_ids": []string{"mem_other"}, "text": "message"}
		if target == "" {
			arguments["reply_within_ms"] = 1
		} else if target == "asking" {
			arguments["question_batch"] = map[string]any{"answerer_member_id": "mem_other", "questions": []any{map[string]any{"id": "q1", "prompt": "Which?", "choices": []any{map[string]any{"id": "a", "label": "A"}}}}}
		} else if target != "" {
			arguments["reply_to_message_id"] = target
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "send", Arguments: arguments})
		if err != nil || result == nil || result.IsError {
			t.Fatalf("send result=%+v err=%v", result, err)
		}
	}
	for _, key := range []string{"", "leave-exact-key"} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "leave", Arguments: map[string]any{"idempotency_key": key}})
		if err != nil || result == nil || result.IsError != (key == "") {
			t.Fatalf("leave %q: %+v %v", key, result, err)
		}
	}
	adminInputs := map[string]map[string]any{
		"create_channel":      {"idempotency_key": "create-once", "name": "Work <&>"},
		"update_channel":      {"channel_id": "chn_test", "expected_revision": 1, "description": "purpose"},
		"set_instruction":     {"channel_id": "chn_test", "expected_revision": 0, "text": ""},
		"set_channel_agents":  {"channel_id": "chn_test", "expected_revision": 1, "member_ids": []string{}},
		"archive_channel":     {"channel_id": "chn_test", "expected_revision": 1},
		"worker_conversation": {"binding_id": "bnd_test"},
		"worker_message":      {"binding_id": "bnd_test", "text": "hello", "idempotency_key": "worker-once"},
		// The Q&A tools forward like the admin tools.
		"question_batch_submit":   {"message_id": "msg_source", "answers": []any{map[string]any{"question_id": "q1", "choice_ids": []any{"a"}}}, "idempotency_key": "answer-once"},
		"question_batch_withdraw": {"message_id": "msg_source", "idempotency_key": "withdraw-once"},
		"question_batches":        {},
	}
	// An explicit null list is refused here, not forwarded as absent.
	for _, call := range []struct {
		method string
		input  map[string]any
	}{
		{"question_batch_submit", map[string]any{"message_id": "msg_source", "idempotency_key": "null-answer",
			"answers": []any{map[string]any{"question_id": "q1", "choice_ids": nil, "text": "t"}}}},
		{"send", map[string]any{"idempotency_key": "null-choices", "channel_id": "chn_global", "recipient_member_ids": []string{"mem_other"}, "text": "message",
			"question_batch": map[string]any{"answerer_member_id": "mem_other", "questions": []any{map[string]any{"id": "q", "prompt": "p", "choices": nil}}}}},
		{"send", map[string]any{"idempotency_key": "null-mentions", "channel_id": "chn_global", "recipient_member_ids": []string{"mem_other"}, "text": "message",
			"mentions": nil}},
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: call.method, Arguments: call.input})
		if err != nil || result == nil || !result.IsError {
			t.Fatalf("%s %v with an explicit null list: %+v %v", call.method, call.input["idempotency_key"], result, err)
		}
	}
	for method, input := range adminInputs {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: method, Arguments: input})
		if err != nil || result == nil || result.IsError || len(result.Content) != 1 || result.StructuredContent != nil {
			t.Fatalf("room admin %s: %+v %v", method, result, err)
		}
	}
	data, err := os.ReadFile(frames)
	if err != nil {
		t.Fatal(err)
	}
	var targets []string
	var batches []bool
	var replyWithinMS []*int64
	leaves := 0
	adminCount := 0
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var frame streamFrame
		if json.Unmarshal([]byte(line), &frame) != nil {
			t.Fatal("invalid fixture frame")
		}
		if envelope := frame.ResultEnvelope; envelope == nil || envelope.Kind != "mcp" || envelope.ServerName != bridge.mcpServer.Name || envelope.ServerVersion != bridge.mcpServer.Version {
			t.Fatalf("tool request does not name its MCP result envelope: %s", line)
		}
		if frame.Method == "send" {
			var input sendInput
			if json.Unmarshal(frame.Input, &input) != nil {
				t.Fatal("invalid send input")
			}
			targets = append(targets, input.ReplyToMessageID)
			batches = append(batches, input.QuestionBatch != nil)
			replyWithinMS = append(replyWithinMS, input.ReplyWithinMS)
		}
		if frame.Method == "leave" {
			leaves++
			if string(frame.Input) != `{"idempotency_key":"leave-exact-key"}` {
				t.Fatalf("leave input=%s", frame.Input)
			}
		}
		if input, ok := adminInputs[frame.Method]; ok {
			var got map[string]any
			want, _ := json.Marshal(input)
			if json.Unmarshal(frame.Input, &got) != nil {
				t.Fatalf("bad room admin frame: %s", line)
			}
			encoded, _ := json.Marshal(got)
			if string(encoded) != string(want) {
				t.Fatalf("%s input changed: %s want %s", frame.Method, encoded, want)
			}
			adminCount++
		}
	}
	if len(targets) != 3 || targets[0] != "" || targets[1] != "msg_parent" || targets[2] != "" {
		t.Fatalf("forwarded targets=%v", targets)
	}
	if batches[0] || batches[1] || !batches[2] {
		t.Fatalf("forwarded question batches=%v", batches)
	}
	if len(replyWithinMS) != 3 || replyWithinMS[0] == nil || *replyWithinMS[0] != 1 || replyWithinMS[1] != nil || replyWithinMS[2] != nil {
		t.Fatalf("forwarded reply_within_ms=%v", replyWithinMS)
	}
	if leaves != 1 {
		t.Fatalf("leave forwarded %d times", leaves)
	}
	if adminCount != len(adminInputs) {
		t.Fatalf("forwarded %d room admin requests", adminCount)
	}
	removed, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "reply", Arguments: map[string]any{}})
	if err == nil && (removed == nil || !removed.IsError) {
		t.Fatal("removed tool accepted")
	}
}

func TestCursorBridgeLaunchesCursorManagedPresence(t *testing.T) {
	executable := fakeTeamupFor(t, "cursor")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bridge, err := Listen(ctx, Options{
		TeamupExecutable: executable,
		Directory:        t.TempDir(),
		Environment:      os.Environ(),
		ConnectorName:    "cursor",
		DisplayName:      "Cursor",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer closeCancel()
		_ = bridge.Close(closeCtx)
	})
	if err = bridge.SetManagedContext(fixtureManagedContext("cursor")); err != nil {
		t.Fatal(err)
	}
	if err = bridge.Bind(bridgeSessionID, &fixturePromptController{sessionID: bridgeSessionID}); err != nil {
		t.Fatal(err)
	}
	configuration := bridge.MCPServer()
	client := mcp.NewClient(&mcp.Implementation{Name: "cursor-bridge-test", Version: "1"}, nil)
	httpClient := &http.Client{Transport: authTransport{token: configuration.Headers[0].Value}}
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: configuration.URL, HTTPClient: httpClient, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{}})
	if err != nil || result == nil || result.IsError {
		t.Fatalf("status result = %#v, %v", result, err)
	}
	evidenceCtx, evidenceCancel := context.WithTimeout(context.Background(), time.Second)
	defer evidenceCancel()
	evidence, err := bridge.AwaitAttach(evidenceCtx)
	if err != nil || evidence.SessionID != bridgeSessionID || evidence.MemberID != "mem_fixture" {
		t.Fatalf("evidence = %#v, %v", evidence, err)
	}
}

func TestBridgeRejectsMismatchedHarnessNames(t *testing.T) {
	_, err := Listen(context.Background(), Options{
		TeamupExecutable: fakeTeamup(t),
		Directory:        t.TempDir(),
		Environment:      os.Environ(),
		ConnectorName:    "cursor",
		DisplayName:      "Copilot",
	})
	if err == nil || !strings.Contains(err.Error(), "harness is invalid") {
		t.Fatalf("err = %v", err)
	}
}

func TestBridgeAcceptsFixedCandidateHarnessNames(t *testing.T) {
	for _, harness := range []struct{ name, display string }{
		{"grok", "Grok Build"}, {"kimi", "Kimi Code"}, {"qwen", "Qwen Code"},
	} {
		t.Run(harness.name, func(t *testing.T) {
			bridge, err := Listen(context.Background(), Options{
				TeamupExecutable: fakeTeamupFor(t, harness.name), Directory: t.TempDir(), Environment: os.Environ(),
				ConnectorName: harness.name, DisplayName: harness.display,
			})
			if err != nil {
				t.Fatal(err)
			}
			closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err = bridge.Close(closeCtx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDeliveryOutcomeIsAtomicIdempotentAndRejectsConflictingContent(t *testing.T) {
	controller := &blockingPromptController{started: make(chan struct{}), release: make(chan struct{})}
	writes := &drainReceiptWriter{}
	bridge := &Bridge{
		sessionID:  bridgeSessionID,
		controller: controller,
		deliveries: make(map[string]*deliveryExecution),
		holdInput:  writes,
	}
	request := streamFrame{ID: 1, InputID: "inp_00000000000000000000000000", Text: "one prompt"}
	bridge.startDelivery(context.Background(), request)
	request.ID = 2
	bridge.startDelivery(context.Background(), request)
	select {
	case <-controller.started:
	case <-time.After(time.Second):
		t.Fatal("native prompt did not start")
	}
	if calls := controller.calls.Load(); calls != 1 {
		t.Fatalf("native calls while duplicate was pending = %d", calls)
	}
	bridge.startDelivery(context.Background(), streamFrame{ID: 3, InputID: request.InputID, Text: "different prompt"})
	close(controller.release)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := bridge.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	responses := map[uint64]streamFrame{}
	for _, frame := range writes.frames(t) {
		if frame.Kind == "delivery_response" {
			responses[frame.ID] = frame
		}
	}
	first, second, conflict := responses[1], responses[2], responses[3]
	if first.Outcome != "succeeded" || second.Outcome != "succeeded" {
		t.Fatalf("same delivery outcomes = %#v, %#v", first, second)
	}
	if conflict.Outcome != "failed" || conflict.Code != "delivery_conflict" {
		t.Fatalf("conflicting outcome = %#v", conflict)
	}
	if calls := controller.calls.Load(); calls != 1 {
		t.Fatalf("delivery executed %d times", calls)
	}
}

func TestExecutePromptPreservesNativeEffectBoundaries(t *testing.T) {
	tests := []struct {
		name    string
		result  acp.PromptResult
		err     error
		outcome string
		code    string
	}{
		{name: "terminal", result: acp.PromptResult{SessionID: bridgeSessionID, StopReason: "end_turn"}, outcome: "succeeded"},
		{name: "cancelled", result: acp.PromptResult{SessionID: bridgeSessionID, StopReason: "cancelled"}, outcome: "outcome_unknown", code: "native_prompt_cancelled"},
		{name: "mismatched", result: acp.PromptResult{SessionID: "33333333-3333-4333-8333-333333333333", StopReason: "end_turn"}, outcome: "outcome_unknown", code: "native_result_unknown"},
		{name: "definite rejection", err: &acp.ControllerError{Operation: "session/prompt", Message: "rejected", DefiniteNoEffect: true}, outcome: "failed", code: "native_not_executed"},
		{name: "response loss", err: &acp.ControllerError{Operation: "session/prompt", Message: "lost", OutcomeUnknown: true}, outcome: "outcome_unknown", code: "native_result_unknown"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			bridge := &Bridge{sessionID: bridgeSessionID, controller: &fixturePromptController{result: test.result, err: test.err}}
			outcome := bridge.executePrompt(context.Background(), "one prompt")
			if outcome.Outcome != test.outcome || outcome.Code != test.code {
				t.Fatalf("outcome=%#v", outcome)
			}
		})
	}
}

type blockingPromptController struct {
	calls   atomic.Int32
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (controller *blockingPromptController) Prompt(_ context.Context, sessionID, _ string) (acp.PromptResult, error) {
	controller.calls.Add(1)
	controller.once.Do(func() { close(controller.started) })
	<-controller.release
	return acp.PromptResult{SessionID: sessionID, StopReason: "end_turn"}, nil
}

type fixturePromptController struct {
	sessionID string
	called    chan string
	result    acp.PromptResult
	err       error
}

func (controller *fixturePromptController) Prompt(_ context.Context, sessionID, text string) (acp.PromptResult, error) {
	if controller.called != nil {
		controller.called <- text
	}
	if controller.err != nil {
		return acp.PromptResult{}, controller.err
	}
	if controller.result.StopReason != "" || controller.result.SessionID != "" {
		return controller.result, nil
	}
	return acp.PromptResult{SessionID: sessionID, StopReason: "end_turn"}, nil
}

type authTransport struct{ token string }

func (transport authTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	clone := request.Clone(request.Context())
	clone.Header.Set("Authorization", transport.token)
	return http.DefaultTransport.RoundTrip(clone)
}

func fakeTeamup(t *testing.T) string {
	return fakeTeamupFor(t, "copilot")
}

func fakeTeamupFor(t *testing.T, connector string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "teamup")
	script := strings.ReplaceAll(`#!/bin/sh
set -eu
test "$1" = connector
test "$2" = __CONNECTOR__
if test "$3" = hold; then
  test "$4" = --session-id
  session_id=$5
  printf '{"kind":"ready","member_id":"mem_fixture","native_subject":"%s"}\n' "$session_id"
  while IFS= read -r line; do
    id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
    kind=$(printf '%s' "$line" | sed -n 's/.*"kind":"\([^"]*\)".*/\1/p')
    if test "$kind" = native_status; then
      continue
    fi
    if test "$kind" = delivery_response; then
      continue
    fi
    if test "$kind" = delivery_enable; then
      if test "${TEAMUP_BRIDGE_FIXTURE_DELIVERY:-}" = 1; then
        printf '{"kind":"delivery_request","id":91,"input_id":"inp_00000000000000000000000000","text":"fixture prompt"}\n'
      fi
      continue
    fi
    method=$(printf '%s' "$line" | sed -n 's/.*"method":"\([^"]*\)".*/\1/p')
    if test -n "${TEAMUP_BRIDGE_FIXTURE_FRAMES:-}"; then
      printf '%s\n' "$line" >> "$TEAMUP_BRIDGE_FIXTURE_FRAMES"
    fi
    if test "$method" = status; then
      printf '{"kind":"tool_response","id":%s,"result":{"attached":true,"connected":true,"member_id":"mem_fixture","native_subject":"%s","channel_ids":["chn_global"],"instructions":[],"delivery_methods":[]}}\n' "$id" "$session_id"
    else
      printf '{"kind":"tool_response","id":%s,"result":{}}\n' "$id"
    fi
  done
  exit 0
fi
test "$3" = tool
test "$4" = --session-id
session_id=$5
test "$6" = --method
method=$7
input=$(dd bs=1048576 count=1 2>/dev/null)
test -n "$input"
if test "$method" = status; then
  printf '{"attached":true,"connected":true,"member_id":"mem_fixture","native_subject":"%s","channel_ids":["chn_global"],"instructions":[],"delivery_methods":[]}\n' "$session_id"
else
  printf '{}\n'
fi
`, "__CONNECTOR__", connector)
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

var _ http.RoundTripper = authTransport{}
var _ io.Writer = (*boundedBuffer)(nil)

// assertToolSurface checks the exact Teamup tool set, with no extra or
// duplicate tool. It mirrors the core connector surface check, which a plugin
// test cannot import.
func assertToolSurface(t *testing.T, tools []*mcp.Tool, names ...string) {
	t.Helper()
	want := map[string]bool{}
	for _, name := range names {
		want[name] = true
	}
	for _, tool := range tools {
		if !want[tool.Name] {
			t.Fatalf("undeclared or duplicate Teamup tool %q", tool.Name)
		}
		delete(want, tool.Name)
	}
	if len(want) != 0 {
		t.Fatalf("missing Teamup tools: %v", want)
	}
}

// A rendered mailbox result arrives as a JSON string and is presented
// verbatim; a structured result stays its JSON.
func TestToolTextPresentsRenderedStringsVerbatim(t *testing.T) {
	if got := toolText([]byte(`"Members: Owner = mem_x\n[msg_y] \"hi\" <b>"`)); got != "Members: Owner = mem_x\n[msg_y] \"hi\" <b>" {
		t.Fatalf("rendered text = %q", got)
	}
	if got := toolText([]byte(`{"message":{"id":"msg_y"}}`)); got != `{"message":{"id":"msg_y"}}` {
		t.Fatalf("structured text = %q", got)
	}
}

// Attachment evidence is read from the status receipt line, whether the
// result is a structured value or text with instruction changes after it.
func TestStatusEvidenceReadsTheReceiptLine(t *testing.T) {
	const subject = "123e4567-e89b-12d3-a456-426614174000"
	text, _ := json.Marshal(`{"attached":true,"member_id":"mem_x","native_subject":"` + subject + `"}` + "\n\n# Channel instruction updates\n[]")
	for _, output := range [][]byte{text, []byte(`{"attached":true,"member_id":"mem_x","native_subject":"` + subject + `"}`)} {
		if member, ok := statusEvidence(output, subject); !ok || member != "mem_x" {
			t.Fatalf("evidence from %s = %q, %v", output, member, ok)
		}
	}
	oversized, _ := json.Marshal(oversizedReceiptMarker + "\n" + `{"attached":true,"member_id":"mem_x","native_subject":"` + subject + `"}`)
	if member, ok := statusEvidence(oversized, subject); !ok || member != "mem_x" {
		t.Fatalf("an oversized whole receipt lost its evidence: %q, %v", member, ok)
	}
	if _, ok := statusEvidence([]byte(`{"attached":false}`), subject); ok {
		t.Fatal("unattached status was accepted as evidence")
	}
}

// The envelope forwards the caller's protocol version, which decides the
// fields the SDK adds to the result.
func TestEnvelopeForwardsTheCallersProtocolVersion(t *testing.T) {
	bridge := &Bridge{mcpServer: mcp.Implementation{Name: "teamup-copilot-managed", Version: "1"}}
	request := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{mcp.MetaKeyProtocolVersion: "2026-07-28"}}}
	got := bridge.envelope(request)
	if *got != (resultEnvelope{Kind: "mcp", ProtocolVersion: "2026-07-28", ServerName: "teamup-copilot-managed", ServerVersion: "1"}) {
		t.Fatalf("envelope = %+v", got)
	}
	if older := bridge.envelope(&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}}); older.ProtocolVersion != "" {
		t.Fatalf("envelope invented a protocol version: %+v", older)
	}
}
