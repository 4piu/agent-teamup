package connectorchat

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestEmptyJSONObjectIsExact(t *testing.T) {
	for _, raw := range []string{"{}", " { } \n"} {
		if !EmptyJSONObject(json.RawMessage(raw)) {
			t.Errorf("EmptyJSONObject(%q) = false", raw)
		}
	}
	for _, raw := range []string{"", "null", `{"value":1}`, "{} {}", "[]"} {
		if EmptyJSONObject(json.RawMessage(raw)) {
			t.Errorf("EmptyJSONObject(%q) = true", raw)
		}
	}
}

func TestRenderDeliveryMessage(t *testing.T) {
	message := DeliveryMessage{ID: "msg_test", SenderMemberID: "mem_sender", ChannelID: "chn_engineer", Priority: "priority", CreatedAt: time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC), RecipientIDs: []string{"mem_receiver"}}
	message.Content.Format = "text/markdown"
	message.Content.Text = "Please review **this**."
	rendered, err := RenderDeliveryMessage(message, InputNames{})
	if err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{"[Teamup message msg_test]", "Channel: chn_engineer", "From: mem_sender", "Priority: priority", "Please review **this**.", "Accepted at: 2026-10-02T12:00:00Z", "Recipients: mem_receiver"} {
		if !strings.Contains(rendered, wanted) {
			t.Errorf("rendered message omits %q: %s", wanted, rendered)
		}
	}
	named, err := RenderDeliveryMessage(message, InputNames{Sender: "Owner", Channel: "engineer", Recipients: map[string]string{"mem_receiver": "Reviewer"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{"Channel: engineer (chn_engineer)", "From: Owner (mem_sender)", "Recipients: Reviewer (mem_receiver)"} {
		if !strings.Contains(named, wanted) {
			t.Errorf("named message omits %q: %s", wanted, named)
		}
	}
	message.Content.Format = "text/html"
	if _, err = RenderDeliveryMessage(message, InputNames{}); err == nil {
		t.Fatal("unsupported format accepted")
	}
}
