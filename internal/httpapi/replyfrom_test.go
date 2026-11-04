package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestReplyFromHTTPInputAndReceipt(t *testing.T) {
	f := newMailboxAPIFixture(t)
	base := strings.TrimSuffix(messageBody(f, "replyfrom"), "}")
	for _, tc := range []struct{ name, fields, reason, text string }{
		{"without", `,"reply_from_member_ids":["` + f.agentMember + `"]`, "reply_from_without_deadline", "reply_from_member_ids needs reply_by or reply_within_ms."},
		{"sender", `,"reply_within_ms":1000,"reply_from_member_ids":["` + f.humanID + `"]`, "reply_from_not_recipient", "Everyone in reply_from_member_ids must be a recipient other than you."},
	} {
		r := f.api.request(http.MethodPost, "/v1/messages", base+tc.fields+"}", f.operator, map[string]string{"Idempotency-Key": tc.name})
		var body struct {
			Error struct {
				Code, Message string
				Details       struct{ Reason string }
			}
		}
		if err := json.Unmarshal(r.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if r.Code != 400 || body.Error.Code != "invalid_reply_deadline" || body.Error.Details.Reason != tc.reason || body.Error.Message != tc.text {
			t.Fatalf("%d %s", r.Code, r.Body.String())
		}
	}
	for _, tc := range []struct {
		name, fields string
		owes         bool
	}{
		{"named", `,"reply_within_ms":1000,"reply_from_member_ids":["` + f.agentMember + `"]`, true},
		{"ordinary", "", false},
	} {
		r := f.api.request(http.MethodPost, "/v1/messages", base+tc.fields+"}", f.operator, map[string]string{"Idempotency-Key": tc.name})
		if r.Code != 201 {
			t.Fatalf("%d %s", r.Code, r.Body.String())
		}
		assertContractSchema(t, "/components/schemas/MessageAdmissionResponse", r.Body.Bytes())
		var body struct {
			Message struct {
				ReadState []map[string]any `json:"read_state"`
			}
		}
		if err := json.Unmarshal(r.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Message.ReadState) != 1 || body.Message.ReadState[0]["owes_reply"] != tc.owes {
			t.Fatalf("receipt=%+v", body)
		}
	}
}

func TestReplyFromHTTPRejectsNullArray(t *testing.T) {
	f := newMailboxAPIFixture(t)
	body := strings.TrimSuffix(messageBody(f, "null"), "}") + `,"reply_from_member_ids":null}`
	r := f.api.request(http.MethodPost, "/v1/messages", body, f.operator, map[string]string{"Idempotency-Key": "null"})
	if r.Code != 400 || !strings.Contains(r.Body.String(), "reply_from_member_ids must be an array") {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
}
