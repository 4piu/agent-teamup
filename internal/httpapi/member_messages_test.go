package httpapi

import (
	"context"
	"net/http"
	"testing"
)

func TestMemberMessagesHTTPWireAndStrictQueries(t *testing.T) {
	f := newMailboxAPIFixture(t)
	path := "/v1/members/" + f.agentMember + "/messages"
	for _, query := range []string{"?limit=0", "?limit=101", "?after_sequence=-1", "?after_sequence=0&after_sequence=1", "?order=bad", "?order=", "?unexpected=1"} {
		r := f.api.request(http.MethodGet, path+query, "", f.agentHandle, nil)
		if r.Code != 400 {
			t.Fatalf("query %s: %d %s", query, r.Code, r.Body)
		}
	}
	for _, suffix := range []string{"", ":summary"} {
		r := f.api.request(http.MethodGet, path+suffix, "", f.agentHandle, nil)
		if r.Code != 200 {
			t.Fatalf("empty query %s: %d %s", suffix, r.Code, r.Body)
		}
		schema := "MemberMessagePage"
		if suffix != "" {
			schema = "MemberMessageSummary"
		}
		assertContractSchema(t, "/components/schemas/"+schema, r.Body.Bytes())
		r = f.api.request(http.MethodGet, "/v1/members/"+f.humanID+"/messages"+suffix, "", f.operator, nil)
		if r.Code != 404 {
			t.Fatalf("person: %d %s", r.Code, r.Body)
		}
	}
	if err := f.api.repo.SetMailPaused(context.Background(), f.agentMember, true); err != nil {
		t.Fatal(err)
	}
	r := f.api.request(http.MethodGet, "/v1/members/"+f.agentMember, "", f.agentHandle, nil)
	if r.Code != 200 {
		t.Fatalf("member: %d %s", r.Code, r.Body)
	}
	assertContractSchema(t, "/components/schemas/Member", r.Body.Bytes())
}
