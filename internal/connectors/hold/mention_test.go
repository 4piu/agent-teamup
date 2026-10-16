package hold

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
	"github.com/4piu/agent-teamup/internal/settings"
)

// The managed hold converts an agent mention to the core's code-point span
// on the way to POST /v1/messages; a plain send carries no mentions key.
func TestManagedHoldForwardsMentions(t *testing.T) {
	wire := roomtest.NewWire()
	wire.Set("m", "POST", "/v1/sessions/agent", roomtest.Reply{Status: 201, Body: `{"session_handle":"hold-m","session":{"id":"ses_m"},"member":{"id":"` + holdQAMember + `","authority_epoch":1},"channel_ids":[],"instructions":[]}`})
	wire.Set("m", "POST", "/v1/messages", roomtest.Reply{Status: 201, Body: `{"message":{"id":"msg_00000000000000000000000000"},"idempotency_replayed":false}`})
	wire.Set("m", "GET", "/v1/snapshot", roomtest.Reply{Status: 200, Body: `{"members":[],"channels":[],"through_sequence":1}`})
	wire.Set("m", "DELETE", "/v1/session", roomtest.Reply{Status: 204})
	wire.Set("m", "PUT", "/v1/session/agent-status", roomtest.Reply{Status: 200, Body: `{}`})
	server := roomtest.NewWireServer(t, wire, "m")
	seedHoldPolicyWire(wire, "m", server.ProjectID, "hold-m", holdQAMember)
	room, err := localroom.NewWithSetup(context.Background(), connectorchat.Passive(context.Background()), localroom.Options{ProjectRoot: server.ProjectRoot,
		ExpectedRoomID: server.ProjectID, Subject: "123e4567-e89b-12d3-a456-426614174000",
		Profile: connectorchat.Profile{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture", DisplayPrefix: "Fixture", Description: "Hold test"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = room.Close(context.Background()) })
	saved := holdProjectSettings
	t.Cleanup(func() { holdProjectSettings = saved })
	holdProjectSettings = func(context.Context) (settings.Settings, error) { return settings.Defaults(), nil }

	plain := `{"idempotency_key":"plain","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_00000000000000000000000005"],"text":"hi @Sam"}`
	mentioning := `{"idempotency_key":"mention","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_00000000000000000000000005"],"text":"hi @Sam",` +
		`"mentions":[{"text":"@Sam","member_id":"mem_00000000000000000000000004"}]}`
	raw := `{"idempotency_key":"raw","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_00000000000000000000000005"],"text":"hi @Sam",` +
		`"mentions":[{"start":3,"length":4,"kind":"member","id":"mem_00000000000000000000000004"}]}`
	for id, input := range []string{plain, mentioning} {
		if _, err := executeManagedTool(context.Background(), room, uint64(id+1), "send", []byte(input), nil); err != nil {
			t.Fatalf("send %s: %v", input, err)
		}
	}
	if _, err := executeManagedTool(context.Background(), room, 3, "send", []byte(raw), nil); err == nil {
		t.Fatal("a raw span was accepted")
	}
	null := `{"idempotency_key":"null","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_00000000000000000000000005"],"text":"hi @Sam","mentions":null}`
	if _, err := executeManagedTool(context.Background(), room, 4, "send", []byte(null), nil); err == nil {
		t.Fatal("a null mentions list was accepted")
	}
	var sends []string
	for _, request := range wire.Requests() {
		if request.Method == "POST" && request.Path == "/v1/messages" {
			sends = append(sends, request.Body)
		}
	}
	if len(sends) != 2 || strings.Contains(sends[0], "mentions") {
		t.Fatalf("send bodies = %q", sends)
	}
	var body struct {
		Mentions []map[string]any `json:"mentions"`
	}
	if err := json.Unmarshal([]byte(sends[1]), &body); err != nil || len(body.Mentions) != 1 ||
		body.Mentions[0]["start"] != float64(3) || body.Mentions[0]["length"] != float64(4) || body.Mentions[0]["kind"] != "member" {
		t.Fatalf("mentions = %s, %v", sends[1], err)
	}
}

// The BYOC hold carries the agent form to its room for conversion.
func TestBYOCHoldForwardsMentions(t *testing.T) {
	owner, fixture := newHoldFixture(t, true, true)
	var room *holdFakeRoom
	fixture.next = func() *holdFakeRoom {
		room = newHoldFakeRoom()
		return room
	}
	saved := holdProjectSettings
	t.Cleanup(func() { holdProjectSettings = saved })
	holdProjectSettings = func(context.Context) (settings.Settings, error) { return settings.Defaults(), nil }
	plain := `{"idempotency_key":"plain","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_0000000000000000000000000d"],"text":"#core"}`
	mentioning := `{"idempotency_key":"mention","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_0000000000000000000000000d"],"text":"#core",` +
		`"mentions":[{"text":"#core","channel_id":"chn_00000000000000000000000040"}]}`
	for id, input := range []string{plain, mentioning} {
		if _, err := owner.toolResult(context.Background(), uint64(id+1), "send", json.RawMessage(input), nil); err != nil {
			t.Fatalf("send: %v", err)
		}
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if len(room.sends) != 2 || room.sends[0].Mentions != nil || len(room.sends[1].Mentions) != 1 ||
		room.sends[1].Mentions[0].ChannelID != "chn_00000000000000000000000040" {
		t.Fatalf("sends = %+v", room.sends)
	}
}
