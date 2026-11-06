package httpapi

import (
	"fmt"
	"net/http"
	"testing"
)

func TestReviewerReadscrollRejectsNoncanonicalFields(t *testing.T) {
	for _, name := range []string{"folded_required", "folded_optional", "mixed_cutoff", "mixed_channel"} {
		t.Run(name, func(t *testing.T) {
			f := newMailboxAPIFixture(t)
			message := admitMailboxMessage(t, f, "review-"+name)
			sequence := message.Message.AcceptedSequence
			body := ""
			switch name {
			case "folded_required":
				body = fmt.Sprintf(`{"THROUGH_SEQUENCE":%d}`, sequence)
			case "folded_optional":
				body = fmt.Sprintf(`{"through_sequence":%d,"CHANNEL_ID":%q}`, sequence, f.channelID)
			case "mixed_cutoff":
				body = fmt.Sprintf(`{"through_sequence":0,"THROUGH_SEQUENCE":%d}`, sequence)
			case "mixed_channel":
				body = fmt.Sprintf(`{"through_sequence":%d,"channel_id":%q,"CHANNEL_ID":%q}`, sequence, f.channelID, f.channelID)
			}
			path := "/v1/members/" + f.agentMember + "/inbox:seen-through"
			response := f.api.request(http.MethodPost, path, body, f.agentHandle, nil)
			if response.Code != http.StatusBadRequest {
				t.Errorf("schema-unknown field must be rejected before marking Seen: body=%s status=%d response=%s", body, response.Code, response.Body.String())
			}
			// The rejected mutation must leave the receipt untouched. A canonical
			// retry can still mark it exactly once.
			canonical := fmt.Sprintf(`{"through_sequence":%d,"channel_id":%q}`, sequence, f.channelID)
			response = f.api.request(http.MethodPost, path, canonical, f.agentHandle, nil)
			if response.Code != http.StatusOK || response.Body.String() != "{\"seen\":1}\n" {
				t.Errorf("invalid body changed the inbox: canonical retry=%d %s", response.Code, response.Body.String())
			}
		})
	}
}
