package connectorchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type workerRoomStep struct {
	method, path string
	status       int
	body         map[string]any
	err          error
}

type workerRoomScript struct {
	t          *testing.T
	steps      []workerRoomStep
	calls      []RoomAdminCall
	intents    []string
	workerBody map[string]any
}

func (room *workerRoomScript) RoomAdmin(ctx context.Context, call RoomAdminCall) (RoomAdminResponse, error) {
	room.t.Helper()
	room.calls = append(room.calls, call)
	room.intents = append(room.intents, IntentOf(ctx))
	if len(room.steps) == 0 {
		room.t.Fatalf("unexpected %s %s", call.Method, call.Path)
	}
	step := room.steps[0]
	room.steps = room.steps[1:]
	if call.Method != step.method || call.Path != step.path {
		room.t.Fatalf("call = %s %s, want %s %s", call.Method, call.Path, step.method, step.path)
	}
	if call.Method == "POST" && strings.HasSuffix(call.Path, "/commands") {
		if err := json.Unmarshal(call.Body, &room.workerBody); err != nil {
			room.t.Fatal(err)
		}
	}
	return RoomAdminResponse{Status: step.status, Body: step.body}, step.err
}

func readyWorkerService(operation string) map[string]any {
	return map[string]any{"services": []any{map[string]any{
		"service_id": "svc_manager", "plugin_id": workerServicePlugin, "availability": "ready",
		"operations": []any{map[string]any{"id": operation, "version": json.Number("1")}},
	}}}
}

func terminalWorkerCommand(result map[string]any) map[string]any {
	return map[string]any{"command": map[string]any{
		"command_id": "cmd_worker", "state": "succeeded", "result": result,
	}}
}

func TestWorkerConversationRunsThroughTheCurrentAgentSession(t *testing.T) {
	result := map[string]any{"binding_id": "bnd_worker", "entries": []any{}, "history": map[string]any{"available": true}, "next_cursor": nil}
	room := &workerRoomScript{t: t, steps: []workerRoomStep{
		{method: "GET", path: "/v1/services", body: readyWorkerService("worker.conversation")},
		{method: "POST", path: "/v1/services/svc_manager/commands", status: 201, body: terminalWorkerCommand(result)},
	}}
	got, err := ExecuteRoomAdmin(Passive(context.Background()), room, ToolWorkerConversation, []byte(`{"binding_id":"bnd_worker","limit":5,"cursor":"older"}`))
	if err != nil || got["binding_id"] != "bnd_worker" || len(room.steps) != 0 {
		t.Fatalf("result=%#v err=%v remaining=%d", got, err, len(room.steps))
	}
	if len(room.intents) != 2 || room.intents[0] != IntentUse || room.intents[1] != IntentUse {
		t.Fatalf("intents = %v", room.intents)
	}
	if room.workerBody["operation_id"] != "worker.conversation" || room.workerBody["operation_version"] != float64(1) {
		t.Fatalf("command = %#v", room.workerBody)
	}
	arguments := room.workerBody["arguments"].(map[string]any)
	if arguments["binding_id"] != "bnd_worker" || arguments["limit"] != float64(5) || arguments["cursor"] != "older" {
		t.Fatalf("arguments = %#v", arguments)
	}
	if key := room.calls[1].IdempotencyKey; !strings.HasPrefix(key, "wc-") || len(key) != 35 {
		t.Fatalf("read key = %q", key)
	}
}

func TestWorkerConversationProcessesUsesIndependentPaging(t *testing.T) {
	result := map[string]any{"scan_id": "scan_1", "rows": []any{map[string]any{"pid": 7}}, "next_cursor": "next", "has_more": true}
	room := &workerRoomScript{t: t, steps: []workerRoomStep{{method: "GET", path: "/v1/services", body: readyWorkerService("worker.processes")}, {method: "POST", path: "/v1/services/svc_manager/commands", status: 201, body: terminalWorkerCommand(result)}}}
	got, err := ExecuteRoomAdmin(Passive(context.Background()), room, ToolWorkerConversation, []byte(`{"binding_id":"bnd_worker","view":"processes","limit":200,"cursor":"process-next"}`))
	if err != nil || got["scan_id"] != "scan_1" {
		t.Fatalf("result=%#v err=%v", got, err)
	}
	if room.workerBody["operation_id"] != "worker.processes" {
		t.Fatalf("command=%#v", room.workerBody)
	}
	arguments := room.workerBody["arguments"].(map[string]any)
	if arguments["limit"] != float64(200) || arguments["cursor"] != "process-next" {
		t.Fatalf("arguments=%#v", arguments)
	}
}

func TestWorkerMessageUsesTheCallerKeyAndKeepsCoreRefusals(t *testing.T) {
	forbidden := codedError{"forbidden"}
	room := &workerRoomScript{t: t, steps: []workerRoomStep{
		{method: "GET", path: "/v1/services", body: readyWorkerService("worker.message")},
		{method: "POST", path: "/v1/services/svc_manager/commands", err: forbidden},
	}}
	_, err := ExecuteRoomAdmin(context.Background(), room, ToolWorkerMessage, []byte(`{"binding_id":"bnd_worker","text":"hello","idempotency_key":"direct-once"}`))
	if !errors.Is(err, forbidden) || strings.Contains(err.Error(), "outcome unknown") {
		t.Fatalf("refusal = %v", err)
	}
	if room.calls[1].IdempotencyKey != "direct-once" || room.workerBody["operation_id"] != "worker.message" {
		t.Fatalf("call=%#v command=%#v", room.calls[1], room.workerBody)
	}
}

func TestWorkerMessageLostResponseExplainsTheSafeRetry(t *testing.T) {
	lost := errors.New("transport lost")
	room := &workerRoomScript{t: t, steps: []workerRoomStep{
		{method: "GET", path: "/v1/services", body: readyWorkerService("worker.message")},
		{method: "POST", path: "/v1/services/svc_manager/commands", err: lost},
	}}
	_, err := ExecuteRoomAdmin(context.Background(), room, ToolWorkerMessage, []byte(`{"binding_id":"bnd_worker","text":"hello","idempotency_key":"direct-once"}`))
	if !errors.Is(err, lost) || !strings.Contains(err.Error(), "outcome unknown") || !strings.Contains(err.Error(), "same idempotency_key") || !strings.Contains(err.Error(), "finds the command again") {
		t.Fatalf("lost result = %v", err)
	}

	discard := &workerRoomScript{t: t, steps: []workerRoomStep{
		{method: "GET", path: "/v1/services", body: readyWorkerService("worker.message-discard")},
		{method: "POST", path: "/v1/services/svc_manager/commands", err: lost},
	}}
	_, err = ExecuteRoomAdmin(context.Background(), discard, ToolWorkerMessage, []byte(`{"action":"discard","turn_id":"trn_00000000000000000000000000"}`))
	if !errors.Is(err, lost) || !strings.Contains(err.Error(), "fresh call") || !strings.Contains(err.Error(), "new command") || strings.Contains(err.Error(), "same idempotency_key") {
		t.Fatalf("lost discard = %v", err)
	}
}

func TestWorkerCancelAndDiscardUseFreshKeysAcrossAttempts(t *testing.T) {
	turnID := "trn_00000000000000000000000000"
	for _, action := range []string{"cancel", "discard"} {
		t.Run(action, func(t *testing.T) {
			operation := "worker.message-" + action
			failed := map[string]any{"command": map[string]any{
				"command_id": "cmd_first", "state": "failed", "terminal_code": "wrong_state", "terminal_summary": "not ready yet",
			}}
			succeeded := terminalWorkerCommand(map[string]any{"turn_id": turnID, "state": action + "led"})
			room := &workerRoomScript{t: t, steps: []workerRoomStep{
				{method: "GET", path: "/v1/services", body: readyWorkerService(operation)},
				{method: "POST", path: "/v1/services/svc_manager/commands", status: 201, body: failed},
				{method: "GET", path: "/v1/services", body: readyWorkerService(operation)},
				{method: "POST", path: "/v1/services/svc_manager/commands", status: 201, body: succeeded},
			}}
			raw := []byte(fmt.Sprintf(`{"action":%q,"turn_id":%q}`, action, turnID))
			if _, err := ExecuteRoomAdmin(context.Background(), room, ToolWorkerMessage, raw); err == nil || !strings.Contains(err.Error(), "wrong_state") {
				t.Fatalf("first attempt = %v", err)
			}
			if result, err := ExecuteRoomAdmin(context.Background(), room, ToolWorkerMessage, raw); err != nil || result["turn_id"] != turnID {
				t.Fatalf("second attempt = %#v, %v", result, err)
			}
			first, second := room.calls[1].IdempotencyKey, room.calls[3].IdempotencyKey
			if first == second || !strings.HasPrefix(first, "wc-") || !strings.HasPrefix(second, "wc-") || len(first) != 35 || len(second) != 35 {
				t.Fatalf("service command keys = %q, %q", first, second)
			}
		})
	}
}

func TestWorkerToolsValidateBeforeLookingUpTheManager(t *testing.T) {
	bad := []struct{ tool, body string }{
		{ToolWorkerConversation, `{}`},
		{ToolWorkerConversation, `{"binding_id":"bnd_worker","view":"item","turn_key":"t"}`},
		{ToolWorkerConversation, `{"binding_id":"bnd_worker","limit":51}`},
		{ToolWorkerMessage, `{"binding_id":"bnd_worker","text":"hello","idempotency_key":"bad key"}`},
		{ToolWorkerMessage, `{"action":"cancel","turn_id":"bad"}`},
		{ToolWorkerMessage, `{"action":"discard","turn_id":"trn_00000000000000000000000000","idempotency_key":"extra"}`},
	}
	for _, test := range bad {
		room := &workerRoomScript{t: t}
		if _, err := ExecuteRoomAdmin(context.Background(), room, test.tool, []byte(test.body)); err == nil || len(room.calls) != 0 {
			t.Fatalf("%s %s: calls=%d err=%v", test.tool, test.body, len(room.calls), err)
		}
	}
}

func TestWorkerToolDescriptionsUseTheFrozenCoordinatorWording(t *testing.T) {
	if !strings.HasPrefix(WorkerToolDescription(ToolWorkerConversation), "For coordinators: read a managed worker's conversation or processes.") {
		t.Fatal(WorkerToolDescription(ToolWorkerConversation))
	}
	if !strings.HasPrefix(WorkerToolDescription(ToolWorkerMessage), "For coordinators: send a managed worker a direct message (not a room message).") {
		t.Fatal(WorkerToolDescription(ToolWorkerMessage))
	}
}

func TestWorkerConversationShrinksPagesUnderTheActualEncoder(t *testing.T) {
	page := func(limit int) map[string]any {
		entries := make([]any, limit)
		for i := range entries {
			entries[i] = map[string]any{
				"source": "native_only", "trigger": "self", "turns": []any{},
				"native": map[string]any{"key": fmt.Sprintf("turn-%d", i), "inputs": []any{}, "items": []any{
					map[string]any{"id": fmt.Sprintf("item-%d", i), "kind": "assistant", "text": map[string]any{"text": strings.Repeat("x", 320), "truncated": false, "bytes": 320}},
				}, "running": false},
				"at": "2026-10-18T00:00:00Z",
			}
		}
		return map[string]any{
			"binding_id": "bnd_worker", "entries": entries,
			"history": map[string]any{"available": true}, "next_cursor": fmt.Sprintf("next-%d", limit),
		}
	}
	room := &workerRoomScript{t: t}
	for _, limit := range []int{4, 2, 1} {
		room.steps = append(room.steps,
			workerRoomStep{method: "GET", path: "/v1/services", body: readyWorkerService("worker.conversation")},
			workerRoomStep{method: "POST", path: "/v1/services/svc_manager/commands", status: 201, body: terminalWorkerCommand(page(limit))},
		)
	}
	presentation := MailboxPresentation{MaxBytes: 900, EncodedSize: func(text string) (int, error) { return len(text), nil }}
	rendered, err := ExecuteWorkerConversationTool(context.Background(), room, []byte(`{"binding_id":"bnd_worker","limit":4}`), presentation)
	if err != nil || rendered.EncodedBytes > presentation.MaxBytes || rendered.Oversized {
		t.Fatalf("rendered=%+v err=%v", rendered, err)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(rendered.Text), &result); err != nil {
		t.Fatal(err)
	}
	if result["next_cursor"] != "next-1" || len(result["entries"].([]any)) != 1 {
		t.Fatalf("result = %#v", result)
	}
	var limits []int
	for _, call := range room.calls {
		if call.Method != "POST" {
			continue
		}
		var command struct {
			Arguments struct {
				Limit int `json:"limit"`
			} `json:"arguments"`
		}
		if err := json.Unmarshal(call.Body, &command); err != nil {
			t.Fatal(err)
		}
		limits = append(limits, command.Arguments.Limit)
	}
	if fmt.Sprint(limits) != "[4 2 1]" {
		t.Fatalf("limits = %v", limits)
	}
}

func TestWorkerConversationBoundsAnIndivisibleEntryAndItem(t *testing.T) {
	bigItem := map[string]any{"id": "item-big", "kind": "assistant", "text": map[string]any{
		"text": strings.Repeat("<&>", 4000), "truncated": false, "bytes": 12000,
	}}
	page := map[string]any{
		"binding_id": "bnd_worker",
		"entries": []any{map[string]any{
			"source": "native_only", "trigger": "self", "turns": []any{},
			"native": map[string]any{"key": "turn-big", "inputs": []any{}, "items": []any{bigItem}, "running": false},
			"at":     "2026-10-18T00:00:00Z",
		}},
		"history": map[string]any{"available": true}, "next_cursor": "after-big",
	}
	item := map[string]any{"binding_id": "bnd_worker", "turn_key": "turn-big", "item": bigItem, "too_large": nil, "unavailable": nil}
	presentation := MailboxPresentation{MaxBytes: 8192, EncodedSize: func(text string) (int, error) {
		// Count the JSON string that an MCP-like outer result carries.
		encoded, err := json.Marshal(text)
		return len(encoded), err
	}}
	for _, test := range []struct {
		name, raw, operation string
		result               map[string]any
	}{
		{"page", `{"binding_id":"bnd_worker","limit":1}`, "worker.conversation", page},
		{"item", `{"binding_id":"bnd_worker","view":"item","turn_key":"turn-big","item_id":"item-big"}`, "worker.conversation-item", item},
	} {
		t.Run(test.name, func(t *testing.T) {
			room := &workerRoomScript{t: t, steps: []workerRoomStep{
				{method: "GET", path: "/v1/services", body: readyWorkerService(test.operation)},
				{method: "POST", path: "/v1/services/svc_manager/commands", status: 201, body: terminalWorkerCommand(test.result)},
			}}
			rendered, err := ExecuteWorkerConversationTool(context.Background(), room, []byte(test.raw), presentation)
			if err != nil || !rendered.Oversized || rendered.EncodedBytes > presentation.MaxBytes {
				t.Fatalf("rendered=%+v err=%v", rendered, err)
			}
			var compact map[string]any
			if err := json.Unmarshal([]byte(rendered.Text), &compact); err != nil {
				t.Fatal(err)
			}
			if compact["too_large"] == nil {
				t.Fatalf("compact = %#v", compact)
			}
			if test.name == "page" {
				if compact["next_cursor"] != "after-big" || compact["omitted_entry"].(map[string]any)["turn_key"] != "turn-big" {
					t.Fatalf("page = %#v", compact)
				}
			} else if compact["item"] != nil || compact["turn_key"] != "turn-big" {
				t.Fatalf("item = %#v", compact)
			}
		})
	}
}
