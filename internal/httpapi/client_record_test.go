package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

func TestClientRecordHTTPRawBoundsAndSelf(t *testing.T) {
	f := newMailboxAPIFixture(t)
	path := "/v1/members/" + f.agentMember + "/client-record"
	r := f.api.request(http.MethodGet, path, "", f.agentHandle, nil)
	if r.Code != 204 || r.Header().Get("Teamup-Revision") != "0" {
		t.Fatalf("missing=%d %s", r.Code, r.Body)
	}
	body := " { \"opaque\": 1 }\n"
	r = f.api.request(http.MethodPut, path, body, f.agentHandle, map[string]string{"Teamup-Revision": "0"})
	if r.Code != 204 {
		t.Fatalf("put=%d %s", r.Code, r.Body)
	}
	r = f.api.request(http.MethodGet, path, "", f.agentHandle, nil)
	if r.Code != 200 || r.Body.String() != body || r.Header().Get("Teamup-Revision") != "1" {
		t.Fatalf("raw=%d %s", r.Code, r.Body)
	}
	r = f.api.request(http.MethodPut, path, "{}", f.agentHandle, map[string]string{"Teamup-Revision": "0"})
	if r.Code != 409 || r.Header().Get("Teamup-Revision") != "1" {
		t.Fatalf("stale=%d %s", r.Code, r.Body)
	}
	r = f.api.request(http.MethodPut, path, "{"+strings.Repeat(" ", 65535)+"}", f.agentHandle, map[string]string{"Teamup-Revision": "1"})
	if r.Code != 413 {
		t.Fatalf("over=%d %s", r.Code, r.Body)
	}
	r = f.api.request(http.MethodPut, path, "{"+strings.Repeat(" ", 65534)+"}", f.agentHandle, map[string]string{"Teamup-Revision": "1"})
	if r.Code != 204 {
		t.Fatalf("bound=%d %s", r.Code, r.Body)
	}
	r = f.api.request(http.MethodGet, "/v1/members/"+f.humanID+"/client-record", "", f.operator, nil)
	if r.Code != 404 {
		t.Fatalf("human=%d %s", r.Code, r.Body)
	}
}
