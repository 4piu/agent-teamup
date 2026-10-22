package connectorchat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestEncodeRoomAdminBuildsOneCoreRequestPerTool(t *testing.T) {
	cases := []struct {
		tool, raw, method, path, body, key string
	}{
		{ToolCreateChannel, `{"idempotency_key":"k1","name":" webui ","description":"Web UI work"}`, "POST", "/v1/channels", `{"name":"webui","description":"Web UI work"}`, "k1"},
		{ToolUpdateChannel, `{"channel_id":"chn_a","expected_revision":3,"description":""}`, "PATCH", "/v1/channels/chn_a", `{"expected_revision":3,"description":""}`, ""},
		{ToolSetInstruction, `{"channel_id":"chn_a","expected_revision":0,"text":"Be brief."}`, "PUT", "/v1/channels/chn_a/instructions", `{"expected_revision":0,"text":"Be brief."}`, ""},
		{ToolSetRoomInstructions, `{"expected_revision":0,"text":"Room policy."}`, "PUT", "/v1/room/instructions", `{"expected_revision":0,"text":"Room policy."}`, ""},
		{ToolSetChannelAgents, `{"channel_id":"chn_a","expected_revision":2,"member_ids":[]}`, "PUT", "/v1/channels/chn_a/cohort", `{"expected_revision":2,"member_ids":[]}`, ""},
		{ToolArchiveChannel, `{"channel_id":"chn_a","expected_revision":2}`, "POST", "/v1/channels/chn_a:archive", `{"expected_revision":2}`, ""},
	}
	for _, c := range cases {
		call, err := EncodeRoomAdmin(c.tool, []byte(c.raw))
		if err != nil || call.Method != c.method || call.Path != c.path || string(call.Body) != c.body || call.IdempotencyKey != c.key {
			t.Fatalf("%s: call=%+v body=%s err=%v", c.tool, call, call.Body, err)
		}
	}
}

func TestEncodeRoomAdminRefusesBeforeAnyRequest(t *testing.T) {
	for _, c := range []struct{ tool, raw string }{
		{ToolCreateChannel, `{"idempotency_key":"bad key","name":"x"}`},
		{ToolCreateChannel, `{"idempotency_key":"k","name":"global"}`},
		{ToolCreateChannel, `{"idempotency_key":"k","name":"x","instruction":"no"}`},
		{ToolUpdateChannel, `{"channel_id":"chn_a","expected_revision":1}`},
		{ToolUpdateChannel, `{"channel_id":"chn_a","expected_revision":0,"name":"x"}`},
		{ToolUpdateChannel, `{"channel_id":"chn_a","expected_revision":1,"name":"  "}`},
		{ToolSetInstruction, `{"channel_id":"chn_a","expected_revision":0}`},
		{ToolSetInstruction, `{"channel_id":"chn_a","expected_revision":-1,"text":""}`},
		{ToolSetRoomInstructions, `{"text":"missing revision"}`},
		{ToolSetRoomInstructions, `{"expected_revision":0}`},
		{ToolSetRoomInstructions, `{"expected_revision":-1,"text":""}`},
		{ToolSetChannelAgents, `{"channel_id":"chn_a","expected_revision":1}`},
		{ToolSetChannelAgents, `{"channel_id":"chn_a","expected_revision":1,"member_ids":["m","m"]}`},
		{ToolArchiveChannel, `{"channel_id":"../x","expected_revision":1}`},
		{"delete_channel", `{}`},
	} {
		room := &fakeAdminRoom{}
		if _, err := ExecuteRoomAdmin(context.Background(), room, c.tool, []byte(c.raw)); err == nil || room.calls != 0 {
			t.Fatalf("%s %s: err=%v calls=%d", c.tool, c.raw, err, room.calls)
		}
	}
}

func TestRoomAdminRoomPolicyReturnsWholePolicy(t *testing.T) {
	policy := sharedPolicy(2, strings.Repeat("whole policy ", 1000))
	role := "agent"
	policy.AuthorRole = &role
	body, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	var response map[string]any
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatal(err)
	}
	room := &fakeAdminRoom{status: 200, response: response}
	receipt, err := ExecuteRoomAdmin(context.Background(), room, ToolSetRoomInstructions, []byte(`{"expected_revision":1,"text":"new policy"}`))
	if err != nil || receipt["text"] != policy.Text || len(receipt) != 6 || room.calls != 1 {
		t.Fatalf("room policy receipt = %+v, %v", receipt, err)
	}
	_, err = ExecuteRoomAdmin(context.Background(), &fakeAdminRoom{err: codedError{"revision_conflict"}}, ToolSetRoomInstructions, []byte(`{"expected_revision":1,"text":"new policy"}`))
	if err == nil || !strings.Contains(err.Error(), "read_instructions") {
		t.Fatalf("room policy stale revision = %v", err)
	}
}

func TestRoomAdminReceiptsAreCompact(t *testing.T) {
	long := strings.Repeat("instruction ", 5000)
	cases := []struct {
		tool, raw string
		response  map[string]any
		want      string
	}{
		{ToolCreateChannel, `{"idempotency_key":"k","name":"ops"}`, map[string]any{"id": "chn_new", "revision": json.Number("1"), "name": "ops"}, `{"channel_id":"chn_new","channel_revision":1,"result":"created"}`},
		{ToolSetInstruction, `{"channel_id":"chn_a","expected_revision":1,"text":"x"}`, map[string]any{"channel_id": "chn_a", "revision": json.Number("2"), "text": long}, `{"channel_id":"chn_a","instruction_revision":2,"result":"updated"}`},
		{ToolSetInstruction, `{"channel_id":"chn_a","expected_revision":2,"text":""}`, map[string]any{"channel_id": "chn_a", "revision": json.Number("3"), "text": ""}, `{"channel_id":"chn_a","instruction_revision":3,"result":"cleared"}`},
		{ToolSetChannelAgents, `{"channel_id":"chn_a","expected_revision":1,"member_ids":["m1"]}`, map[string]any{"channel": map[string]any{"id": "chn_a", "revision": json.Number("2")}, "member_ids": []any{"m1"}}, `{"channel_id":"chn_a","channel_revision":2,"result":"updated"}`},
		{ToolArchiveChannel, `{"channel_id":"chn_a","expected_revision":2}`, map[string]any{"id": "chn_a", "revision": json.Number("3")}, `{"channel_id":"chn_a","channel_revision":3,"result":"archived"}`},
	}
	for _, c := range cases {
		receipt, err := ExecuteRoomAdmin(context.Background(), &fakeAdminRoom{status: 201, response: c.response}, c.tool, []byte(c.raw))
		encoded, _ := json.Marshal(receipt)
		if err != nil || string(encoded) != c.want {
			t.Fatalf("%s: receipt=%s err=%v", c.tool, encoded, err)
		}
	}
}

func TestRoomAdminConflictNamesTheNextRead(t *testing.T) {
	stale := codedError{"revision_conflict"}
	_, err := ExecuteRoomAdmin(context.Background(), &fakeAdminRoom{err: stale}, ToolSetInstruction, []byte(`{"channel_id":"chn_a","expected_revision":1,"text":"x"}`))
	if !errors.Is(err, stale) || !strings.Contains(err.Error(), "read_instructions") {
		t.Fatalf("instruction conflict = %v", err)
	}
	_, err = ExecuteRoomAdmin(context.Background(), &fakeAdminRoom{err: stale}, ToolArchiveChannel, []byte(`{"channel_id":"chn_a","expected_revision":1}`))
	if !errors.Is(err, stale) || !strings.Contains(err.Error(), "room_snapshot") {
		t.Fatalf("channel conflict = %v", err)
	}
	forbidden := codedError{"forbidden"}
	_, err = ExecuteRoomAdmin(context.Background(), &fakeAdminRoom{err: forbidden}, ToolArchiveChannel, []byte(`{"channel_id":"chn_a","expected_revision":1}`))
	if err != error(forbidden) {
		t.Fatalf("a worker's refusal is the core's own: %v", err)
	}
}

func TestCreateReceiptTellsAReplayFromANewChannel(t *testing.T) {
	raw := []byte(`{"idempotency_key":"k","name":"ops"}`)
	body := map[string]any{"id": "chn_new", "revision": json.Number("1")}
	for status, want := range map[int]string{201: "created", 200: "replayed"} {
		receipt, err := ExecuteRoomAdmin(context.Background(), &fakeAdminRoom{status: status, response: body}, ToolCreateChannel, raw)
		if err != nil || receipt["result"] != want {
			t.Fatalf("status %d: receipt=%v err=%v", status, receipt, err)
		}
	}
}

func TestOneCallAcceptsRoomAdminTools(t *testing.T) {
	for _, tool := range RoomAdminTools {
		if !ValidOneCallMethod(tool) {
			t.Fatalf("%s is not a one-call method", tool)
		}
	}
	if err := validateOneCallInput(ToolCreateChannel, []byte(`{"idempotency_key":"k","name":"global"}`)); err == nil {
		t.Fatal("one-call input is validated before attachment")
	}
	if err := validateOneCallInput(ToolCreateChannel, []byte(`{"idempotency_key":"k","name":"Global"}`)); err != nil {
		t.Fatalf("only the exact name global is reserved: %v", err)
	}
}

type codedError struct{ code string }

func (failure codedError) Error() string {
	return "Teamup API returned HTTP 409 (" + failure.code + ")"
}
func (failure codedError) APIErrorCode() string { return failure.code }

func TestRoomAdminCallsAreUses(t *testing.T) {
	room := &fakeAdminRoom{response: map[string]any{"id": "chn_a", "revision": json.Number("2")}}
	if _, err := ExecuteRoomAdmin(Passive(context.Background()), room, ToolArchiveChannel, []byte(`{"channel_id":"chn_a","expected_revision":1}`)); err != nil {
		t.Fatal(err)
	}
	if room.intent != IntentUse {
		t.Fatalf("intent = %q", room.intent)
	}
}

type fakeAdminRoom struct {
	calls    int
	intent   string
	status   int
	response map[string]any
	err      error
}

func (room *fakeAdminRoom) RoomAdmin(ctx context.Context, _ RoomAdminCall) (RoomAdminResponse, error) {
	room.calls++
	room.intent = IntentOf(ctx)
	status := room.status
	if status == 0 {
		status = 200
	}
	return RoomAdminResponse{Status: status, Body: room.response}, room.err
}

func TestRoomAdminLostResponsesAreUncertainNotFailures(t *testing.T) {
	lost := errors.New("Teamup API transport failed")
	room := &fakeAdminRoom{err: lost}
	_, err := ExecuteRoomAdmin(context.Background(), room, ToolCreateChannel, []byte(`{"idempotency_key":"k","name":"ops"}`))
	if !errors.Is(err, lost) || !strings.Contains(err.Error(), "outcome unknown") || !strings.Contains(err.Error(), "same idempotency_key") || room.calls != 1 {
		t.Fatalf("lost create = %v, calls = %d", err, room.calls)
	}
	_, err = ExecuteRoomAdmin(context.Background(), &fakeAdminRoom{err: lost}, ToolSetInstruction, []byte(`{"channel_id":"chn_a","expected_revision":1,"text":"x"}`))
	if !errors.Is(err, lost) || !strings.Contains(err.Error(), "outcome unknown") || !strings.Contains(err.Error(), "read_instructions") {
		t.Fatalf("lost instruction = %v", err)
	}
	// A 2xx whose body cannot be read: the change was made.
	_, err = ExecuteRoomAdmin(context.Background(), &fakeAdminRoom{status: 200, response: map[string]any{"name": "no id"}}, ToolArchiveChannel, []byte(`{"channel_id":"chn_a","expected_revision":1}`))
	if err == nil || !strings.Contains(err.Error(), "the change was made") || !strings.Contains(err.Error(), "room_snapshot") {
		t.Fatalf("unreadable receipt = %v", err)
	}
}
