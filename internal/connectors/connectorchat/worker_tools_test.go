package connectorchat

import (
	"context"
	"encoding/json"
	"errors"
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
	if !errors.Is(err, lost) || !strings.Contains(err.Error(), "outcome unknown") || !strings.Contains(err.Error(), "same idempotency_key") {
		t.Fatalf("lost result = %v", err)
	}

	discard := &workerRoomScript{t: t, steps: []workerRoomStep{
		{method: "GET", path: "/v1/services", body: readyWorkerService("worker.message-discard")},
		{method: "POST", path: "/v1/services/svc_manager/commands", err: lost},
	}}
	_, err = ExecuteRoomAdmin(context.Background(), discard, ToolWorkerMessage, []byte(`{"action":"discard","turn_id":"trn_00000000000000000000000000"}`))
	if !errors.Is(err, lost) || !strings.Contains(err.Error(), "same call") || strings.Contains(err.Error(), "same idempotency_key") {
		t.Fatalf("lost discard = %v", err)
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
	if !strings.HasPrefix(WorkerToolDescription(ToolWorkerConversation), "For coordinators: read a managed worker's turns.") {
		t.Fatal(WorkerToolDescription(ToolWorkerConversation))
	}
	if !strings.HasPrefix(WorkerToolDescription(ToolWorkerMessage), "For coordinators: send a managed worker a direct message (not a room message).") {
		t.Fatal(WorkerToolDescription(ToolWorkerMessage))
	}
}
