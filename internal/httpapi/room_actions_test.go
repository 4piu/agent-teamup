package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRoomActionsHTTPIsOperatorOrCoordinatorAndMatchesTheContract(t *testing.T) {
	f := newMailboxAPIFixture(t)
	sent := admitMailboxMessage(t, f, "room-actions-http")
	inbox := "/v1/members/" + f.agentMember + "/inbox"
	if r := f.api.request(http.MethodPost, inbox+":acknowledge", `{"ids":["`+sent.Message.ID+`"]}`, f.agentHandle, nil); r.Code != http.StatusOK {
		t.Fatalf("ack=%d %s", r.Code, r.Body.String())
	}
	to := strconv.FormatInt(time.Now().Add(time.Hour).UnixMicro(), 10)
	path := "/v1/members/" + f.agentMember + "/room-actions?from_us=0&to_us=" + to
	r := f.api.request(http.MethodGet, path, "", f.operator, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("operator=%d %s", r.Code, r.Body.String())
	}
	assertContractSchema(t, "/components/schemas/RoomActionsPage", r.Body.Bytes())
	var page struct {
		Sent         []roomActionSentDocument         `json:"sent"`
		Acknowledged []roomActionAcknowledgedDocument `json:"acknowledged"`
		HasMore      bool                             `json:"has_more"`
		NextCursor   *string                          `json:"next_cursor"`
	}
	decodeResponse(t, r, &page)
	if len(page.Acknowledged) != 1 || page.Acknowledged[0].MessageID != sent.Message.ID || page.Acknowledged[0].SessionID == nil ||
		!strings.HasPrefix(*page.Acknowledged[0].SessionID, "ses_") || page.HasMore || page.NextCursor != nil || page.Sent == nil {
		t.Fatalf("page=%s", r.Body.String())
	}
	// A worker-profile agent is not a coordinator.
	if r := f.api.request(http.MethodGet, path, "", f.agentHandle, nil); r.Code != http.StatusForbidden {
		t.Fatalf("plain agent=%d %s", r.Code, r.Body.String())
	}
	for _, bad := range []string{
		"/v1/members/" + f.agentMember + "/room-actions?from_us=0",
		"/v1/members/" + f.agentMember + "/room-actions?from_us=x&to_us=1",
		"/v1/members/" + f.agentMember + "/room-actions?from_us=0&to_us=1&unexpected=1",
		"/v1/members/" + f.agentMember + "/room-actions?from_us=0&to_us=1&limit=101",
		"/v1/members/" + f.agentMember + "/room-actions?from_us=0&to_us=1&cursor=nope",
		"/v1/members/" + f.agentMember + "/room-actions?from_us=0&to_us=1&limit=0",
		"/v1/members/" + f.agentMember + "/room-actions?from_us=0&to_us=1&limit=-1",
		"/v1/members/" + f.agentMember + "/room-actions?from_us=0&to_us=1&limit=",
		"/v1/members/" + f.agentMember + "/room-actions?from_us=0&to_us=1&cursor=",
	} {
		if r := f.api.request(http.MethodGet, bad, "", f.operator, nil); r.Code != http.StatusBadRequest {
			t.Errorf("%s=%d %s", bad, r.Code, r.Body.String())
		}
	}
	// Omitted limit and cursor still use the defaults.
	if r := f.api.request(http.MethodGet, "/v1/members/"+f.agentMember+"/room-actions?from_us=0&to_us=1", "", f.operator, nil); r.Code != http.StatusOK {
		t.Fatalf("defaults=%d %s", r.Code, r.Body.String())
	}
	if r := f.api.request(http.MethodGet, "/v1/members/mem_00000000000000000000000000/room-actions?from_us=0&to_us=1", "", f.operator, nil); r.Code != http.StatusNotFound {
		t.Fatalf("unknown member=%d %s", r.Code, r.Body.String())
	}
}
