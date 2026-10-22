package connectorchat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestQuotaWorkerToolsKeepCallerKeyAndTypedCoreRefusal(t *testing.T) {
	for _, tc := range []struct{ tool, operation, input string }{
		{ToolWorkerAdd, "worker.spawn", `{"harness_id":"claude","idempotency_key":"same-key"}`},
		{ToolWorkerAdd, "worker.enroll", `{"harness_id":"codex","native_conversation_id":"exact-native","idempotency_key":"same-key"}`},
		{ToolWorkerRemove, "worker.remove", `{"binding_id":"bnd_worker","expected_revision":1,"conversation":"keep","idempotency_key":"same-key"}`},
		{ToolWorkerClear, "worker.clear", `{"binding_id":"bnd_worker","expected_revision":1,"idempotency_key":"same-key"}`},
		{ToolWorkerCompact, "worker.compact", `{"binding_id":"bnd_worker","expected_revision":1,"idempotency_key":"same-key"}`},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			forbidden := codedError{"forbidden"}
			room := &workerRoomScript{t: t, steps: []workerRoomStep{{method: "GET", path: "/v1/services", body: readyWorkerService(tc.operation)}, {method: "POST", path: "/v1/services/svc_manager/commands", err: forbidden}}}
			_, err := ExecuteRoomAdmin(context.Background(), room, tc.tool, []byte(tc.input))
			if !errors.Is(err, forbidden) {
				t.Fatalf("refusal=%v", err)
			}
			if room.calls[1].IdempotencyKey != "same-key" || room.workerBody["operation_id"] != tc.operation {
				t.Fatalf("call=%+v body=%+v", room.calls[1], room.workerBody)
			}
			arguments := room.workerBody["arguments"].(map[string]any)
			if _, exists := arguments["idempotency_key"]; exists {
				t.Fatal("service key leaked into op arguments")
			}
			if !strings.Contains(WorkerToolDescription(tc.tool), "coordinators only") {
				t.Fatal("description omits authority")
			}
		})
	}
}

func TestQuotaWorkerControlRejectsInvalidArgumentsBeforeAnyRequest(t *testing.T) {
	for _, input := range []string{`{"binding_id":"bnd_a","expected_revision":1}`, `{"binding_id":"bnd_a","expected_revision":0,"idempotency_key":"key"}`, `{"binding_id":"bnd_a","expected_revision":1,"idempotency_key":"bad key"}`, `{"binding_id":"bnd_a","expected_revision":1,"idempotency_key":"key","extra":true}`} {
		room := &workerRoomScript{t: t}
		if _, err := ExecuteRoomAdmin(context.Background(), room, ToolWorkerClear, []byte(input)); err == nil {
			t.Fatalf("accepted %s", input)
		}
		if len(room.calls) != 0 {
			t.Fatal("invalid request was sent")
		}
	}
	call, err := encodeWorker(ToolWorkerRemove, []byte(`{"binding_id":"bnd_a","expected_revision":2,"conversation":"archive","confirm":"archive-conversation","idempotency_key":"once"}`))
	if err != nil {
		t.Fatal(err)
	}
	var arguments map[string]any
	_ = json.Unmarshal(call.Worker.Arguments, &arguments)
	if arguments["confirm"] != "archive-conversation" {
		t.Fatalf("arguments=%v", arguments)
	}
}
