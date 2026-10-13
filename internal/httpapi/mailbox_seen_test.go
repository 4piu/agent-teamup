package httpapi

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/activity"
)

func TestSeenHTTPMatchesWireAndGETsNeverReport(t *testing.T) {
	f := newMailboxAPIFixture(t)
	first := admitMailboxMessage(t, f, "seen-http")
	second := admitMailboxMessage(t, f, "seen-http-other")
	base := "/v1/members/" + f.agentMember + "/inbox"
	for _, path := range []string{base, base + "/summary", "/v1/messages/" + first.Message.ID, "/v1/messages"} {
		r := f.api.request(http.MethodGet, path, "", f.agentHandle, nil)
		if r.Code != http.StatusOK || strings.Contains(r.Body.String(), `"seen_at"`) {
			t.Fatalf("GET %s=%d %s", path, r.Code, r.Body.String())
		}
	}
	body := `{"ids":["` + first.Message.ID + `","` + first.Message.ID + `","msg_00000000000000000000000000"]}`
	r := f.api.request(http.MethodPost, base+":seen", body, f.agentHandle, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("seen=%d %s", r.Code, r.Body.String())
	}
	assertContractSchema(t, "/components/schemas/SeenResponse", r.Body.Bytes())
	var result struct {
		Items []seenItemDocument `json:"items"`
	}
	decodeResponse(t, r, &result)
	if len(result.Items) != 2 || result.Items[0].ID != first.Message.ID || result.Items[0].State != "unread" || result.Items[0].SeenAt == nil || result.Items[1].State != "not_found" {
		t.Fatalf("seen=%#v", result)
	}
	seen := *result.Items[0].SeenAt
	r = f.api.request(http.MethodGet, base, "", f.agentHandle, nil)
	var page inboxPageDocument
	decodeResponse(t, r, &page)
	if page.UnreadTotal != 2 || len(page.Messages) != 2 || page.Messages[0].ReadState[0].SeenAt == nil || page.Messages[1].ReadState[0].SeenAt != nil {
		t.Fatalf("inbox=%#v", page)
	}
	r = f.api.request(http.MethodPost, base+":acknowledge", `{"ids":["`+first.Message.ID+`"]}`, f.agentHandle, nil)
	assertContractSchema(t, "/components/schemas/AcknowledgeResponse", r.Body.Bytes())
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"seen_at":"`+seen+`"`) {
		t.Fatalf("ack=%d %s", r.Code, r.Body.String())
	}
	if r := f.api.request(http.MethodPost, base+":seen", body, f.operator, nil); r.Code != http.StatusForbidden {
		t.Fatalf("wrong owner=%d %s", r.Code, r.Body.String())
	}
	for _, body := range []string{`{"ids":[]}`, `{"ids":["ntc_00000000000000000000000000"]}`, `{"ids":["bad"]}`, `{"ids":["` + second.Message.ID + `"],"unexpected":true}`} {
		if r := f.api.request(http.MethodPost, base+":seen", body, f.agentHandle, nil); r.Code != http.StatusBadRequest {
			t.Fatalf("invalid=%d %s", r.Code, r.Body.String())
		}
	}
}

func TestSeenIsPassiveDrainFinalizerEvenWithUseHeader(t *testing.T) {
	f := newMailboxAPIFixture(t)
	sent := admitMailboxMessage(t, f, "seen-during-drain")
	ready := true
	installReadyHandler(t, f.api, &ready)
	gate := activity.New(activity.Config{StartupGrace: time.Millisecond, IdleTimeout: time.Hour, Recheck: time.Millisecond})
	gate.SetReady()
	f.api.server.gate = gate
	before := gate.Snapshot().LastUse
	gate.BeginDrain()
	f.api.repo.BeginDrain()
	ready = false
	body := `{"ids":["` + sent.Message.ID + `"]}`
	r := f.api.request(http.MethodPost, "/v1/members/"+f.agentMember+"/inbox:seen", body, f.agentHandle, map[string]string{activity.IntentHeader: activity.IntentUse})
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"seen_at"`) {
		t.Fatalf("seen drain=%d %s", r.Code, r.Body.String())
	}
	if !gate.Snapshot().LastUse.Equal(before) {
		t.Fatal("seen counted as use")
	}
	// Retirement is checked separately, without the unrelated close route's
	// readiness gate.
	f = newMailboxAPIFixture(t)
	sent = admitMailboxMessage(t, f, "seen-retired")
	body = `{"ids":["` + sent.Message.ID + `"]}`
	if r := f.api.request(http.MethodDelete, "/v1/session", "", f.agentHandle, nil); r.Code != http.StatusNoContent {
		t.Fatalf("close=%d %s", r.Code, r.Body.String())
	}
	if r := f.api.request(http.MethodPost, "/v1/members/"+f.agentMember+"/inbox:seen", body, f.agentHandle, nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("retired=%d %s", r.Code, r.Body.String())
	}
}
