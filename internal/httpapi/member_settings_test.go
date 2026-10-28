package httpapi

import (
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/internal/chat"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/settings"
)

// A member is told its own effective settings, in the bootstrap and in the
// snapshot an agent reads after config.changed; an operator, acting as a
// member or not, is told the room values.
func TestMembersAreToldTheirOwnEffectiveSettings(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	room, _ := settings.NewSnapshot(settings.Defaults())
	var overridden string
	fixture.server.settingsSnapshotFor = func(memberID string) settings.Snapshot {
		if memberID != overridden {
			return room
		}
		effective, err := settings.EffectiveFor(room, map[string]int64{"normal_delay_ms": 2000})
		if err != nil {
			t.Fatal(err)
		}
		return effective
	}
	response := fixture.joinAndBootstrap(`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"a","display_name":"A"}`)
	var a struct {
		SessionHandle string            `json:"session_handle"`
		Member        memberDocument    `json:"member"`
		Settings      settings.Snapshot `json:"settings"`
	}
	decodeResponse(t, response, &a)
	if response.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	overridden = a.Member.ID
	bResponse := fixture.joinAndBootstrap(`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"b","display_name":"B"}`)
	var b struct {
		SessionHandle string            `json:"session_handle"`
		Settings      settings.Snapshot `json:"settings"`
	}
	decodeResponse(t, bResponse, &b)
	if b.Settings.Revision != room.Revision || b.Settings.Values != room.Values {
		t.Fatalf("B bootstrap settings = %+v, want the room's", b.Settings)
	}
	// A is overridden from the first call that names it; its bootstrap above ran
	// before the ID was known, so read the snapshot now.
	snapshot := func(handle string) snapshotDocument {
		t.Helper()
		got := fixture.request(http.MethodGet, "/v1/snapshot", "", handle, nil)
		if got.Code != http.StatusOK {
			t.Fatalf("snapshot status=%d body=%s", got.Code, got.Body.String())
		}
		var document snapshotDocument
		decodeResponse(t, got, &document)
		return document
	}
	if got := snapshot(a.SessionHandle).Settings; got.Values.NormalDelayMS != 2000 || got.Revision == room.Revision {
		t.Fatalf("A snapshot settings = %+v, want its overrides and its own revision", got)
	}
	if got := snapshot(b.SessionHandle).Settings; got.Revision != room.Revision || got.Values != room.Values {
		t.Fatalf("B snapshot settings = %+v, want the room's", got)
	}
	operator, _ := bootstrapOperator(t, fixture, true)
	if got := snapshot(operator).Settings; got.Revision != room.Revision || got.Values != room.Values {
		t.Fatalf("operator snapshot settings = %+v, want the room's", got)
	}
	// A rejoining A gets the overrides in its bootstrap.
	again := fixture.request(http.MethodPost, "/v1/sessions/agent", `{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"a","display_name":"A"}`, "", nil)
	var rejoined struct {
		Settings settings.Snapshot `json:"settings"`
	}
	decodeResponse(t, again, &rejoined)
	if rejoined.Settings.Values.NormalDelayMS != 2000 {
		t.Fatalf("A bootstrap settings = %+v (status %d)", rejoined.Settings, again.Code)
	}
}

func TestEventDocumentNamesTheMemberItIsAddressedTo(t *testing.T) {
	event := chat.PublicDurableEvent{Sequence: 3, EventType: "config.changed", TargetMemberID: "mem_00000000000000000000000000"}
	if got := durableEventDocument(event); got.TargetMemberID != event.TargetMemberID {
		t.Fatalf("document = %+v", got)
	}
	assertContractSchema(t, "/components/schemas/PublicDurableEvent", marshalDocument(t, durableEventDocument(chat.PublicDurableEvent{
		Sequence: 3, EventType: "config.changed", ActorRole: "system", ResourceType: "room", ResourceID: "prj_00000000000000000000000000",
		TargetMemberID: "mem_00000000000000000000000000"})))
}

func marshalDocument(t *testing.T, document any) []byte {
	t.Helper()
	encoded, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
