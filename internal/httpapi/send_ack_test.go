package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
)

func TestSendAcknowledgmentsHTTP(t *testing.T) {
	t.Run("JSON", func(t *testing.T) { testSendAcknowledgmentsHTTP(t, false) })
	t.Run("multipart", func(t *testing.T) { testSendAcknowledgmentsHTTP(t, true) })
}

func testSendAcknowledgmentsHTTP(t *testing.T, withFiles bool) {
	f := newMailboxAPIFixture(t)
	incoming := admitMailboxMessage(t, f, "incoming-ack")
	for _, valid := range []bool{false, true} {
		recipients := []string{f.humanID}
		if !valid {
			recipients = []string{"mem_00000000000000000000000000"}
		}
		body, err := json.Marshal(map[string]any{
			"channel_id": f.channelID, "recipient_member_ids": recipients,
			"content":         map[string]string{"format": "text/plain", "text": "handled"},
			"acknowledge_ids": []string{incoming.Message.ID},
		})
		if err != nil {
			t.Fatal(err)
		}
		wireBody := string(body)
		headers := map[string]string{"Idempotency-Key": "reply-ack"}
		if withFiles {
			var contentType string
			wireBody, contentType = multipartSend(t, wireBody, testFile{"handled.txt", "text/plain", []byte("handled")})
			headers["Content-Type"] = contentType
		}
		response := f.api.request(http.MethodPost, "/v1/messages", wireBody, f.agentHandle, headers)
		if valid && response.Code != http.StatusCreated || !valid && response.Code != http.StatusNotFound {
			t.Fatalf("send = %d %s", response.Code, response.Body)
		}
		if valid {
			assertContractSchema(t, "/components/schemas/MessageAdmissionResponse", response.Body.Bytes())
			var receipt struct {
				Acknowledgments []chat.AckItem `json:"acknowledgments"`
			}
			decodeResponse(t, response, &receipt)
			if len(receipt.Acknowledgments) != 1 || receipt.Acknowledgments[0].ID != incoming.Message.ID || receipt.Acknowledgments[0].State != chat.EntryAcknowledged {
				t.Fatalf("acknowledgments = %+v", receipt.Acknowledgments)
			}
		}
		message, err := f.api.repo.GetMessageFor(context.Background(), chat.EventViewer{}, incoming.Message.ID)
		if err != nil {
			t.Fatal(err)
		}
		want := chat.EntryUnread
		if valid {
			want = chat.EntryAcknowledged
		}
		if len(message.ReadState) != 1 || message.ReadState[0].State != want {
			t.Fatalf("send accepted=%v read state=%+v", valid, message.ReadState)
		}
	}
}
