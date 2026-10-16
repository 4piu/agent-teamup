package chat

import (
	"strings"
	"testing"
)

// The refusal for a priority outside the accepted set names the reconnect
// step, because a connector from an older build relays server errors to its
// agent unchanged and is otherwise unable to say what went wrong.
func TestPriorityRefusalNamesTheAcceptedValuesAndTheReconnectStep(t *testing.T) {
	for _, want := range []string{"urgent, normal or low", "If you didn't choose this value", "older build", "reconnect its MCP server"} {
		if !strings.Contains(PriorityRefusal, want) {
			t.Errorf("refusal %q lacks %q", PriorityRefusal, want)
		}
	}
	_, err := prepareMessageRequest(SendMessageRequest{
		IdempotencyKey: "key_1", ChannelID: "chn_00000000000000000000000000",
		RecipientIDs: []string{"mem_00000000000000000000000000"}, ContentFormat: "text/plain", ContentText: "x", Priority: "priority",
	})
	if err == nil || !strings.Contains(err.Error(), PriorityRefusal) {
		t.Fatalf("the retired value = %v", err)
	}
}
