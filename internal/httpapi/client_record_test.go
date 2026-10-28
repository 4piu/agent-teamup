package httpapi

import (
	"encoding/json"
	"net/http"
	"os"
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

func TestP4aOpenAPIRecordAndQuerySchemas(t *testing.T) {
	raw, err := os.ReadFile("../../protocol/openapi-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths      map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if err = json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/members/{member_id}/client-record", "/v1/members/{member_id}/messages", "/v1/members/{member_id}/messages:summary"} {
		if len(spec.Paths[path]) == 0 {
			t.Errorf("missing path %s", path)
		}
	}
	for _, schema := range []string{"MemberMessagePage", "MemberMessageSummary", "MessagePrioritySummary", "InstructionChanges"} {
		if len(spec.Components.Schemas[schema]) == 0 {
			t.Errorf("missing schema %s", schema)
		}
	}
}

func TestClientRecordHTTPInvalidInputAndUnchangedState(t *testing.T) {
	f := newMailboxAPIFixture(t)
	path := "/v1/members/" + f.agentMember + "/client-record"
	for _, revision := range []string{"", "-1", "1.2", "00", "+0", "9223372036854775807"} {
		r := f.api.request(http.MethodPut, path, `{}`, f.agentHandle, map[string]string{"Teamup-Revision": revision})
		if r.Code != 400 {
			t.Fatalf("revision %q: %d %s", revision, r.Code, r.Body)
		}
	}
	r := f.api.request(http.MethodPut, path, `{"bad":`, f.agentHandle, map[string]string{"Teamup-Revision": "0"})
	if r.Code != 400 {
		t.Fatalf("invalid JSON: %d %s", r.Code, r.Body)
	}
	r = f.api.request(http.MethodGet, path, "", f.agentHandle, nil)
	if r.Code != 204 || r.Header().Get("Teamup-Revision") != "0" {
		t.Fatalf("invalid write changed record: %d %s", r.Code, r.Body)
	}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		r = f.api.request(method, path+"?unexpected=1", `{}`, f.agentHandle, map[string]string{"Teamup-Revision": "0"})
		if r.Code != 400 {
			t.Fatalf("query: %d %s", r.Code, r.Body)
		}
	}
	r = f.api.request(http.MethodPost, path, `{}`, f.agentHandle, nil)
	if r.Code != 405 {
		t.Fatalf("method: %d %s", r.Code, r.Body)
	}
}
