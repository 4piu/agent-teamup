package httpapi

import (
	"encoding/json"
	"testing"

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
