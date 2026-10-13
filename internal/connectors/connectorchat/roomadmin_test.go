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
		{ToolSetChannelAgents, `{"channel_id":"chn_a","expected_revision":1}`},
		{ToolSetChannelAgents, `{"channel_id":"chn_a","expected_revision":1,"member_ids":["m","m"]}`},
		{ToolArchiveChannel, `{"channel_id":"../x","expected_revision":1}`},
		{"delete_channel", `{}`},
	} {
		room := &fakeAdminRoom{}
		if _, err := ExecuteRoomAdmin(context.Background(), room, c.tool, []byte(c.raw), func(error) string { return "" }); err == nil || room.calls != 0 {
			t.Fatalf("%s %s: err=%v calls=%d", c.tool, c.raw, err, room.calls)
		}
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
		receipt, err := ExecuteRoomAdmin(context.Background(), &fakeAdminRoom{response: c.response}, c.tool, []byte(c.raw), func(error) string { return "" })
		encoded, _ := json.Marshal(receipt)
		if err != nil || string(encoded) != c.want {
			t.Fatalf("%s: receipt=%s err=%v", c.tool, encoded, err)
		}
	}
}

func TestRoomAdminConflictNamesTheNextRead(t *testing.T) {
	stale := errors.New("Teamup API returned HTTP 409 (revision_conflict): resource revision is stale")
	codeOf := func(err error) string {
		if errors.Is(err, stale) {
			return "revision_conflict"
		}
		return ""
	}
	_, err := ExecuteRoomAdmin(context.Background(), &fakeAdminRoom{err: stale}, ToolSetInstruction, []byte(`{"channel_id":"chn_a","expected_revision":1,"text":"x"}`), codeOf)
	if !errors.Is(err, stale) || !strings.Contains(err.Error(), "read_instructions") {
		t.Fatalf("instruction conflict = %v", err)
	}
	_, err = ExecuteRoomAdmin(context.Background(), &fakeAdminRoom{err: stale}, ToolArchiveChannel, []byte(`{"channel_id":"chn_a","expected_revision":1}`), codeOf)
	if !errors.Is(err, stale) || !strings.Contains(err.Error(), "room_snapshot") {
		t.Fatalf("channel conflict = %v", err)
	}
	forbidden := errors.New("Teamup API returned HTTP 403 (forbidden): operation is not authorized")
	_, err = ExecuteRoomAdmin(context.Background(), &fakeAdminRoom{err: forbidden}, ToolArchiveChannel, []byte(`{"channel_id":"chn_a","expected_revision":1}`), func(error) string { return "forbidden" })
	if err != forbidden {
		t.Fatalf("a worker's refusal is the core's own: %v", err)
	}
}

func TestRoomAdminCallsAreUses(t *testing.T) {
	room := &fakeAdminRoom{response: map[string]any{"id": "chn_a", "revision": json.Number("2")}}
	if _, err := ExecuteRoomAdmin(Passive(context.Background()), room, ToolArchiveChannel, []byte(`{"channel_id":"chn_a","expected_revision":1}`), func(error) string { return "" }); err != nil {
		t.Fatal(err)
	}
	if room.intent != IntentUse {
		t.Fatalf("intent = %q", room.intent)
	}
}

type fakeAdminRoom struct {
	calls    int
	intent   string
	response map[string]any
	err      error
}

func (room *fakeAdminRoom) RoomAdmin(ctx context.Context, _ RoomAdminCall) (map[string]any, error) {
	room.calls++
	room.intent = IntentOf(ctx)
	return room.response, room.err
}
