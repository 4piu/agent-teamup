package connectorchat

import (
	"context"
	"errors"
	"testing"
)

func TestS12WorkerRoutes(t *testing.T) {
	for _, tc := range []struct{ tool, raw, method, path string }{
		{"hosts", `{}`, "GET", "/v1/hosts"},
		{"worker_create", `{"kind":"create","args":{"host":"svc_host","template":"dev","folder":"/work","model":"sonnet","effort":null,"display_name":"Dev","description":""},"idempotency_key":"once"}`, "POST", "/v1/workers"},
		{"worker_command", `{"member_id":"mem_worker","kind":"pause","args":{},"idempotency_key":"once"}`, "POST", "/v1/workers/mem_worker/commands"},
		{"worker_history", `{"member_id":"mem_worker","limit":5,"before":"cmd_before"}`, "GET", "/v1/workers/mem_worker/commands?before=cmd_before&limit=5"},
	} {
		call, err := EncodeRoomAdmin(tc.tool, []byte(tc.raw))
		if err != nil {
			t.Errorf("%s: %v", tc.tool, err)
			continue
		}
		if call.Method != tc.method || call.Path != tc.path {
			t.Errorf("%s: %+v", tc.tool, call)
		}
	}
}

func TestS12WorkerToolsReturnAtAdmission(t *testing.T) {
	for _, tc := range []struct {
		tool, raw string
		response  map[string]any
		want      string
	}{
		{ToolWorkerCreate, `{"kind":"create","args":{"display_name":"Dev"},"idempotency_key":"once"}`, map[string]any{"member_id": "mem_worker", "command": map[string]any{"command_id": "cmd_c", "kind": "create", "state": "pending", "args": map[string]any{"display_name": "Dev"}}}, "Creating Dev… (cmd_c)"},
		{ToolWorkerCommand, `{"member_id":"mem_worker","kind":"pause","args":{},"idempotency_key":"once"}`, map[string]any{"command_id": "cmd_p", "kind": "pause", "state": "done", "result_text": ""}, "pause: done"},
		{ToolWorkerCommand, `{"member_id":"mem_worker","kind":"start","args":{},"idempotency_key":"once"}`, map[string]any{"command_id": "cmd_s", "kind": "start", "state": "refused", "result_text": "The worker is stopped."}, "start: refused · The worker is stopped."},
	} {
		room := &fakeAdminRoom{status: 201, response: tc.response}
		receipt, err := ExecuteRoomAdmin(context.Background(), room, tc.tool, []byte(tc.raw))
		if err != nil {
			t.Fatal(err)
		}
		if room.calls != 1 {
			t.Fatalf("%d requests; admission must return immediately", room.calls)
		}
		rendered, err := RenderMailboxReceipt(receipt, MailboxPresentation{MaxBytes: 8192, EncodedSize: func(text string) (int, error) { return len(text), nil }})
		if err != nil || rendered.Text != tc.want {
			t.Fatalf("text=%q err=%v", rendered.Text, err)
		}
	}
	refusal := codedError{"forbidden"}
	room := &fakeAdminRoom{err: refusal}
	if _, err := ExecuteRoomAdmin(context.Background(), room, ToolWorkerCommand, []byte(`{"member_id":"mem_worker","kind":"clear","args":{},"idempotency_key":"once"}`)); !errors.Is(err, refusal) {
		t.Fatalf("refusal=%v", err)
	}
	for _, tc := range []struct{ tool, raw string }{
		{"worker_conversation", `{}`}, {"worker_message", `{}`}, {"worker_add", `{}`}, {"worker_remove", `{}`}, {"worker_clear", `{}`}, {"worker_compact", `{}`},
		{ToolWorkerCommand, `{"member_id":"mem_worker","kind":"clear","args":{},"idempotency_key":"once","binding_id":"old"}`},
		{ToolWorkerCommand, `{"member_id":"mem_worker","kind":"clear","args":{},"idempotency_key":"bad key"}`},
		{ToolWorkerHistory, `{"member_id":"mem_worker","limit":101}`},
	} {
		room := &fakeAdminRoom{}
		if _, err := ExecuteRoomAdmin(context.Background(), room, tc.tool, []byte(tc.raw)); err == nil || room.calls != 0 {
			t.Fatalf("accepted %s %s: %v", tc.tool, tc.raw, err)
		}
	}
}
