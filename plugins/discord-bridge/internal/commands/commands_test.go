package commands

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/discord"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/teamup"
)

const (
	testMember  = "mem_00000000000000000000000000"
	testAgent   = "mem_11111111111111111111111111"
	testChannel = "chn_00000000000000000000000000"
)

var testScope = Scope{ApplicationID: "10", GuildID: "20", ChannelID: "30", OwnerUserID: "40"}

func baseEvent(command discord.Command, options ...discord.Option) discord.Event {
	return discord.Event{ID: "50", ApplicationID: "10", GuildID: "20", ChannelID: "30", UserID: "40", Token: "memory-only", Command: command, Options: options}
}

func stringOption(name, value string) discord.Option {
	return discord.Option{Name: name, Kind: discord.OptionKindString, String: value}
}

func integerOption(name string, value int64) discord.Option {
	return discord.Option{Name: name, Kind: discord.OptionKindInteger, Integer: value}
}

func validSendOptions() []discord.Option {
	return []discord.Option{
		stringOption("channel", testChannel), stringOption("recipient", testAgent),
		stringOption("content", "hello"), stringOption("importance", "high"),
		stringOption("method_id", "fixture/queue"), integerOption("method_version", 1),
		stringOption("arguments", `{ "text": "hello", "number": 1 }`),
	}
}

func TestParseValidatesScopeBeforeCommandData(t *testing.T) {
	event := baseEvent(discord.CommandSend, discord.Option{Name: "bad", Kind: "invalid"})
	event.ApplicationID = "wrong"
	event.Malformed = true
	_, err := Parse(event, testScope)
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("error = %v", err)
	}
	for _, mutate := range []func(*discord.Event){
		func(value *discord.Event) { value.GuildID = "wrong" },
		func(value *discord.Event) { value.ChannelID = "wrong" },
		func(value *discord.Event) { value.UserID = "wrong" },
	} {
		event := baseEvent(discord.CommandStatus)
		mutate(&event)
		if _, err := Parse(event, testScope); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("wrong scope error = %v", err)
		}
	}
}

func TestParseSendCanonicalizesArguments(t *testing.T) {
	parsed, err := Parse(baseEvent(discord.CommandSend, validSendOptions()...), testScope)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Send == nil || parsed.Send.ChannelID != testChannel || parsed.Send.RecipientID != testAgent ||
		parsed.Send.Importance != "high" || parsed.Send.MethodVersion != 1 || string(parsed.Send.Arguments) != `{"number":1,"text":"hello"}` {
		t.Fatalf("parsed = %#v", parsed)
	}
}

func TestParseRejectsMalformedUnknownDuplicateAndCrossTypeOptions(t *testing.T) {
	tests := map[string]discord.Event{
		"malformed framing": func() discord.Event { value := baseEvent(discord.CommandStatus); value.Malformed = true; return value }(),
		"unknown command":   baseEvent(discord.Command("other")),
		"status option":     baseEvent(discord.CommandStatus, stringOption("channel", testChannel)),
		"unknown option":    baseEvent(discord.CommandSend, append(validSendOptions(), stringOption("unknown", "x"))...),
		"duplicate":         baseEvent(discord.CommandSend, append(validSendOptions(), stringOption("content", "again"))...),
		"wrong type":        baseEvent(discord.CommandSend, integerOption("channel", 1)),
		"missing required":  baseEvent(discord.CommandSend, stringOption("channel", testChannel)),
		"bad importance": func() discord.Event {
			options := validSendOptions()
			options[3].String = "urgent"
			return baseEvent(discord.CommandSend, options...)
		}(),
		"array arguments": func() discord.Event {
			options := validSendOptions()
			options[6].String = `[]`
			return baseEvent(discord.CommandSend, options...)
		}(),
		"null arguments": func() discord.Event {
			options := validSendOptions()
			options[6].String = `null`
			return baseEvent(discord.CommandSend, options...)
		}(),
		"trailing arguments": func() discord.Event {
			options := validSendOptions()
			options[6].String = `{} {}`
			return baseEvent(discord.CommandSend, options...)
		}(),
		"zero version": func() discord.Event {
			options := validSendOptions()
			options[5].Integer = 0
			return baseEvent(discord.CommandSend, options...)
		}(),
		"invalid utf8": baseEvent(discord.CommandSend, stringOption("channel", testChannel), stringOption("recipient", testAgent), stringOption("content", string([]byte{0xff})), stringOption("importance", "normal")),
		"content NUL":  baseEvent(discord.CommandSend, stringOption("channel", testChannel), stringOption("recipient", testAgent), stringOption("content", "bad\x00text"), stringOption("importance", "normal")),
	}
	for name, event := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(event, testScope); !errors.Is(err, ErrMalformed) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestParseEnforcesUTF8ByteBounds(t *testing.T) {
	options := validSendOptions()
	options[2].String = strings.Repeat("x", discord.MaximumOptionStringBytes)
	if _, err := Parse(baseEvent(discord.CommandSend, options...), testScope); err != nil {
		t.Fatalf("exact content bound rejected: %v", err)
	}
	options[2].String += "x"
	if _, err := Parse(baseEvent(discord.CommandSend, options...), testScope); !errors.Is(err, ErrMalformed) {
		t.Fatalf("oversize content error = %v", err)
	}
	options = validSendOptions()
	options[2].String = strings.Repeat("界", discord.MaximumOptionStringBytes/3+1)
	if _, err := Parse(baseEvent(discord.CommandSend, options...), testScope); !errors.Is(err, ErrMalformed) {
		t.Fatalf("multibyte oversize content error = %v", err)
	}
}

func TestParseRecentDefaultsAndBounds(t *testing.T) {
	parsed, err := Parse(baseEvent(discord.CommandRecent), testScope)
	if err != nil || parsed.Recent == nil || parsed.Recent.Limit != 5 {
		t.Fatalf("parsed = %#v, err = %v", parsed, err)
	}
	parsed, err = Parse(baseEvent(discord.CommandRecent, stringOption("channel", testChannel), integerOption("limit", 10)), testScope)
	if err != nil || parsed.Recent.ChannelID != testChannel || parsed.Recent.Limit != 10 {
		t.Fatalf("parsed = %#v, err = %v", parsed, err)
	}
	for _, limit := range []int64{0, 11} {
		if _, err := Parse(baseEvent(discord.CommandRecent, integerOption("limit", limit)), testScope); !errors.Is(err, ErrMalformed) {
			t.Fatalf("limit %d error = %v", limit, err)
		}
	}
	query, err := BuildRecentQuery(*parsed.Recent, testMember, 42)
	if err != nil || query.Get("recipient_member_id") != testMember || query.Get("channel_id") != testChannel ||
		query.Get("at_or_before_sequence") != "42" || query.Get("limit") != "10" {
		t.Fatalf("query = %v, err = %v", query, err)
	}
	if _, err := BuildRecentQuery(RecentOptions{Limit: 11}, testMember, 42); err == nil {
		t.Fatal("invalid query limit accepted")
	}
}

func snapshotFixture() teamup.Snapshot {
	var snapshot teamup.Snapshot
	snapshot.Project.ProjectID = "prj_00000000000000000000000000"
	snapshot.Members = []json.RawMessage{
		json.RawMessage(`{"id":"` + testMember + `","kind":"human","display_name":"Owner","status":"active","online":false}`),
		json.RawMessage(`{"id":"` + testAgent + `","kind":"agent","display_name":"Worker","status":"active","online":true}`),
	}
	snapshot.Channels = []json.RawMessage{json.RawMessage(`{"id":"` + testChannel + `","name":"global","status":"active"}`)}
	snapshot.Live = json.RawMessage(`{"members":[{"member_id":"` + testMember + `","online":false},{"member_id":"` + testAgent + `","online":true,"agent_status":{"methods":[{"method_id":"fixture/queue","contract_version":1,"display_label":"Queue","maximum_arguments_bytes":128}],"availability":{"state":"available"},"work_state":"idle"}}],"runtime":{"state":"ready","idle_grace_active":false}}`)
	return snapshot
}

func TestRoomFromSnapshotAndBuildOnlineAgentSend(t *testing.T) {
	room, err := RoomFromSnapshot(snapshotFixture())
	if err != nil {
		t.Fatal(err)
	}
	agent := room.Members[testAgent]
	if !agent.Online || agent.Availability != "available" || agent.WorkState != "idle" || len(agent.Methods) != 1 {
		t.Fatalf("agent = %#v", agent)
	}
	parsed, err := Parse(baseEvent(discord.CommandSend, validSendOptions()...), testScope)
	if err != nil {
		t.Fatal(err)
	}
	request, key, err := BuildSend(baseEvent(discord.CommandSend), *parsed.Send, room)
	if err != nil {
		t.Fatal(err)
	}
	if request.Content.Format != "text/plain" || request.OfflineAgentBehavior != "reject" || request.ExternalActor.ExternalSystem != "discord" ||
		request.ExternalActor.ExternalActorRef != "40" || request.CorrelationID != "discord-interaction:50" || len(request.RecipientMemberIDs) != 1 ||
		request.AgentDelivery == nil || request.AgentDelivery.MethodID != "fixture/queue" || string(request.AgentDelivery.Arguments) != `{"number":1,"text":"hello"}` {
		t.Fatalf("request = %#v", request)
	}
	if key != IdempotencyKey("10", "50") || !strings.HasPrefix(key, "discord.") || len(key) != 72 {
		t.Fatalf("key = %q", key)
	}
	if key == IdempotencyKey("11", "50") || key == IdempotencyKey("10", "51") {
		t.Fatal("idempotency key did not bind both application and interaction")
	}
}

func TestBuildSendCrossFieldRules(t *testing.T) {
	room, err := RoomFromSnapshot(snapshotFixture())
	if err != nil {
		t.Fatal(err)
	}
	event := baseEvent(discord.CommandSend)
	base := SendOptions{ChannelID: testChannel, RecipientID: testAgent, Content: "hello", Importance: "normal"}
	if _, _, err := BuildSend(event, base, room); err == nil || !strings.Contains(err.Error(), "require a method") {
		t.Fatalf("missing method error = %v", err)
	}
	unsupported := base
	unsupported.HasMethodID, unsupported.MethodID = true, "fixture/other"
	unsupported.HasVersion, unsupported.MethodVersion = true, 1
	if _, _, err := BuildSend(event, unsupported, room); err == nil || !strings.Contains(err.Error(), "not currently supported") {
		t.Fatalf("unsupported error = %v", err)
	}
	offlineRoom := room
	agent := offlineRoom.Members[testAgent]
	agent.Online = false
	offlineRoom.Members[testAgent] = agent
	if _, _, err := BuildSend(event, unsupported, offlineRoom); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("offline error = %v", err)
	}
	human := base
	human.RecipientID = testMember
	withMethod := human
	withMethod.HasMethodID, withMethod.MethodID = true, "fixture/queue"
	if _, _, err := BuildSend(event, withMethod, room); err == nil || !strings.Contains(err.Error(), "human recipients") {
		t.Fatalf("human method error = %v", err)
	}
	request, _, err := BuildSend(event, human, room)
	if err != nil || request.AgentDelivery != nil {
		t.Fatalf("human request = %#v, err = %v", request, err)
	}
}

func TestBuildSendDefaultsArgumentsObjectAndEnforcesAdvertisedBytes(t *testing.T) {
	room, err := RoomFromSnapshot(snapshotFixture())
	if err != nil {
		t.Fatal(err)
	}
	options := SendOptions{ChannelID: testChannel, RecipientID: testAgent, Content: "hello", Importance: "normal",
		HasMethodID: true, MethodID: "fixture/queue", HasVersion: true, MethodVersion: 1}
	request, _, err := BuildSend(baseEvent(discord.CommandSend), options, room)
	if err != nil || request.AgentDelivery == nil || string(request.AgentDelivery.Arguments) != `{}` {
		t.Fatalf("request = %#v, err = %v", request, err)
	}
	options.HasArguments = true
	options.Arguments = json.RawMessage(`{"value":"` + strings.Repeat("x", 128) + `"}`)
	if _, _, err := BuildSend(baseEvent(discord.CommandSend), options, room); err == nil || !strings.Contains(err.Error(), "advertised bound") {
		t.Fatalf("oversize error = %v", err)
	}
	options.Arguments = json.RawMessage(`[]`)
	if _, _, err := BuildSend(baseEvent(discord.CommandSend), options, room); err == nil || !strings.Contains(err.Error(), "JSON object") {
		t.Fatalf("non-object error = %v", err)
	}
}

func TestRoomFromSnapshotRejectsDuplicateAndInvalidLiveData(t *testing.T) {
	snapshot := snapshotFixture()
	snapshot.Members = append(snapshot.Members, snapshot.Members[0])
	if _, err := RoomFromSnapshot(snapshot); err == nil {
		t.Fatal("duplicate member accepted")
	}
	snapshot = snapshotFixture()
	snapshot.Live = json.RawMessage(`{"members":[{"member_id":"mem_missing","online":true}],"runtime":{"state":"ready","idle_grace_active":false}}`)
	if _, err := RoomFromSnapshot(snapshot); err == nil {
		t.Fatal("unknown live member accepted")
	}
	snapshot = snapshotFixture()
	snapshot.Live = json.RawMessage(`{"members":[{"member_id":"` + testAgent + `","online":true,"agent_status":{"methods":[{"method_id":"fixture/queue","contract_version":1,"display_label":"Queue","maximum_arguments_bytes":0}],"availability":{"state":"available"},"work_state":"idle"}}],"runtime":{"state":"ready","idle_grace_active":false}}`)
	if _, err := RoomFromSnapshot(snapshot); err == nil {
		t.Fatal("invalid method bound accepted")
	}
}
