package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestFixtureHostPinSurvivesFailedBootstrapAndSubjectSwitch(t *testing.T) {
	m1 := membershipPin{MemberID: "mem_00000000000000000000000000", AuthorityEpoch: 1}
	m2 := membershipPin{MemberID: "mem_00000000000000000000000004", AuthorityEpoch: 1}
	selected, replayed := m1, false
	var bootstraps []*membershipPin
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/sessions/agent:join":
			_ = json.NewEncoder(w).Encode(map[string]any{"outcome": "enrolled", "replayed": replayed, "member": map[string]any{"id": selected.MemberID, "authority_epoch": selected.AuthorityEpoch}})
		case "/v1/sessions/agent":
			var request struct {
				Pin *membershipPin `json:"pinned_member"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			bootstraps = append(bootstraps, request.Pin)
			w.WriteHeader(503)
			_, _ = io.WriteString(w, `{"error":{"code":"server_stopping"}}`)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	client := &publicClient{http: server.Client()}
	client.http.Transport = &rewriteFixtureTransport{base: http.DefaultTransport, url: server.URL}
	f := &fixture{client: client, subjects: make(map[string]*fixtureSubject)}
	call := func(kind, subject, key string) {
		t.Helper()
		if _, err := f.attach(controlCommand{Command: kind, Subject: subject, DisplayName: subject, RequestID: key}, nil); err == nil {
			t.Fatal("unexpected bootstrap success")
		}
	}
	call("attach", "A", "join-1") // The join commits, but bootstrap fails.
	call("reconnect", "B", "")
	call("reconnect", "A", "")
	if !reflect.DeepEqual(bootstraps, []*membershipPin{&m1, nil, &m1}) {
		t.Fatalf("bootstrap pins=%+v", bootstraps)
	}
	selected, replayed = m2, true
	call("attach", "A", "old-key")
	if len(bootstraps) != 3 || f.pins["A"] != m1 {
		t.Fatal("replayed join replaced pin or bootstrapped")
	}
	replayed = false
	call("attach", "A", "fresh-key")
	if len(bootstraps) != 4 || !reflect.DeepEqual(bootstraps[3], &m2) || f.pins["A"] != m2 {
		t.Fatal("fresh join did not persist selected incarnation")
	}
}
