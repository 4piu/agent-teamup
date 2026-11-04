package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

// ROOMSCALE B-2: the unread summary is the inbox's unseen set by channel, and
// it follows the inbox's refusals.
func TestUnreadSummaryRouteMatchesInbox(t *testing.T) {
	f := newMailboxAPIFixture(t)
	first := admitMailboxMessage(t, f, "unread-first")
	admitMailboxMessage(t, f, "unread-second")
	path := "/v1/members/" + f.agentMember + "/unread"
	r := f.api.request(http.MethodGet, path, "", f.agentHandle, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("unread=%d %s", r.Code, r.Body.String())
	}
	assertContractSchema(t, "/components/schemas/UnreadSummary", r.Body.Bytes())
	var summary struct {
		Total    int `json:"total"`
		Urgent   int `json:"urgent"`
		Channels []struct {
			Unread       int    `json:"unread"`
			FirstMessage string `json:"first_unread_message_id"`
		} `json:"channels"`
	}
	decodeResponse(t, r, &summary)
	if summary.Total != 2 || len(summary.Channels) != 1 || summary.Channels[0].Unread != 2 || summary.Channels[0].FirstMessage != first.Message.ID {
		t.Fatalf("summary = %+v", summary)
	}
	var inbox struct {
		Total int `json:"unseen_total"`
	}
	decodeResponse(t, f.api.request(http.MethodGet, "/v1/members/"+f.agentMember+"/inbox", "", f.agentHandle, nil), &inbox)
	if inbox.Total != summary.Total {
		t.Fatalf("inbox total %d, summary %d", inbox.Total, summary.Total)
	}
	if r := f.api.request(http.MethodGet, "/v1/members/"+f.humanID+"/unread", "", f.agentHandle, nil); r.Code != http.StatusForbidden {
		t.Fatalf("other member=%d %s", r.Code, r.Body.String())
	}
	if r := f.api.request(http.MethodGet, path+"?limit=5", "", f.agentHandle, nil); r.Code != http.StatusBadRequest {
		t.Fatalf("query=%d %s", r.Code, r.Body.String())
	}
	if r := f.api.request(http.MethodGet, path, "", "", nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous=%d %s", r.Code, r.Body.String())
	}
}

// ROOMSCALE B-7: before_sequence on the question-batches route.
func TestQuestionBatchesBeforeSequenceRefusesAfter(t *testing.T) {
	f := newMailboxAPIFixture(t)
	base := "/v1/members/" + f.humanID + "/question-batches?state=answered"
	r := f.api.request(http.MethodGet, base+"&after_sequence=0&before_sequence=9", "", f.operator, nil)
	if r.Code != http.StatusBadRequest || !strings.Contains(r.Body.String(), "Use after_sequence or before_sequence, not both.") {
		t.Fatalf("both=%d %s", r.Code, r.Body.String())
	}
	r = f.api.request(http.MethodGet, base+"&before_sequence=9", "", f.operator, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("before=%d %s", r.Code, r.Body.String())
	}
	assertContractSchema(t, "/components/schemas/QuestionBatchPage", r.Body.Bytes())
	var page map[string]any
	decodeResponse(t, r, &page)
	if value, present := page["total"]; !present || value != nil {
		t.Fatalf("answered total = %v (present %v), want null", value, present)
	}
	if page["next_before_sequence"] != float64(9) {
		t.Fatalf("empty page next_before_sequence = %v", page["next_before_sequence"])
	}
	if r := f.api.request(http.MethodGet, base+"&before_sequence=0", "", f.operator, nil); r.Code != http.StatusBadRequest {
		t.Fatalf("zero=%d %s", r.Code, r.Body.String())
	}
}
