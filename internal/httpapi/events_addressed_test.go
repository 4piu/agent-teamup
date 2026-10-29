package httpapi

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
)

func TestDurableMessageAddressedPreservesFalseAndOmitsServiceField(t *testing.T) {
	for _, addressed := range []*bool{boolAddressed(false), boolAddressed(true), nil} {
		e := chat.PublicDurableEvent{ResourceType: "message", Addressed: addressed}
		body, err := json.Marshal(durableEventDocument(e))
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err = json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		value, present := got["addressed"]
		if addressed == nil {
			if present {
				t.Fatalf("service projection contains addressed: %s", body)
			}
		} else if !present || value != *addressed {
			t.Fatalf("lost addressed: %s", body)
		}
	}
}
func boolAddressed(v bool) *bool { return &v }

func TestAddressedMessageDocumentsConformToOpenAPI(t *testing.T) {
	for _, value := range []bool{true, false} {
		doc := durableEventDocument(chat.PublicDurableEvent{Sequence: 1, EventType: "message.accepted", CommittedAt: time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC), ActorRole: "agent", ResourceType: "message", ResourceID: "msg_00000000000000000000000001", Addressed: boolAddressed(value)})
		body, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		assertContractSchema(t, "/components/schemas/PublicDurableEvent", body)
	}
	if doc := durableEventDocument(chat.PublicDurableEvent{ResourceType: "member", Addressed: boolAddressed(false)}); doc.Addressed != nil {
		t.Fatal("addressed leaked onto non-message event")
	}
}
