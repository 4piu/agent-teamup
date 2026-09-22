package connectorchat

import (
	"encoding/json"
	"strings"
	"testing"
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
	message := DeliveryMessage{ID: "msg_test", SenderMemberID: "mem_sender", ChannelID: "chn_engineer", Importance: "high"}
	message.Content.Format = "text/markdown"
	message.Content.Text = "Please review **this**."
	rendered, err := RenderDeliveryMessage(message)
	if err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{"[Teamup message msg_test]", "Channel: chn_engineer", "From: mem_sender", "Importance: high", "Please review **this**.", "use Teamup tools"} {
		if !strings.Contains(rendered, wanted) {
			t.Errorf("rendered message omits %q: %s", wanted, rendered)
		}
	}
	message.Content.Format = "text/html"
	if _, err = RenderDeliveryMessage(message); err == nil {
		t.Fatal("unsupported format accepted")
	}
}
