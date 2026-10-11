package hold

import (
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/messagewire"
)

func TestAdmissionReceiptBoundIncludesBridgeFrame(t *testing.T) {
	message := messagewire.Message{Content: messagewire.Content{Format: "text/plain", Text: strings.Repeat("<&>\\\"\x01é\u2028", 500)}, RecipientMemberIDs: []string{}, ReadState: []messagewire.ReadState{}}
	key := strings.Repeat("k", 128)
	bound, err := messagewire.SendReceiptBytes(message, key)
	if err != nil {
		t.Fatal(err)
	}
	result, err := connectorchat.RenderMailboxReceipt(map[string]any{"message": message, "idempotency_replayed": false, "idempotency_key": key, "push": false, "access": "pull_only", "presence_scope": "latest_verified_call"}, connectorchat.MailboxPresentation{MaxBytes: int(bound), EncodedSize: func(text string) (int, error) { return toolResponseSize(^uint64(0), text) }})
	if err != nil || result.Oversized {
		t.Fatalf("admission bound=%d, actual=%d oversized=%t err=%v", bound, result.EncodedBytes, result.Oversized, err)
	}
}
