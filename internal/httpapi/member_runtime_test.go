package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"
)

func TestMemberRuntimeHTTPValidationOrderingAndSurfaceParity(t *testing.T) {
	f := newMailboxAPIFixture(t)
	assertSurfaces := func(id string) map[string]any {
		t.Helper()
		live, err := f.api.repo.ReadLiveSnapshot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, member := range live.Members {
			if member.MemberID != id {
				continue
			}
			encoded, err := json.Marshal(member)
			if err != nil {
				t.Fatal(err)
			}
			assertCanonicalMemberSurfaces(t, f.api, f.operator, id, encoded)
			var document map[string]any
			if err := json.Unmarshal(encoded, &document); err != nil {
				t.Fatal(err)
			}
			for _, old := range []string{"status", "reason", "observed_at"} {
				if _, ok := document[old]; ok {
					t.Fatalf("legacy member field %s: %s", old, encoded)
				}
			}
			return document
		}
		t.Fatalf("live member %s missing", id)
		return nil
	}
	human := assertSurfaces(f.humanID)
	if human["activity"] != nil || human["presence"] != "online" {
		t.Fatalf("human = %#v", human)
	}
	at := time.Now().UTC()
	statusBody := func(status string, at any, reason any) string {
		encoded, err := json.Marshal(map[string]any{"status": status, "observed_at": at, "reason": reason,
			"limit_hold": nil, "native_support": map[string]bool{"start": true, "queue": false, "steer": false, "interrupt": false}})
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	reason := map[string]any{"code": "human_answer", "summary": "Waiting for a human answer."}
	for _, body := range []string{
		statusBody("waiting", at, nil), statusBody("waiting", nil, reason), statusBody("waiting", time.Time{}, reason),
		statusBody("waiting", at.Add(24*time.Hour), reason),
	} {
		r := f.api.request(http.MethodPut, "/v1/session/agent-status", body, f.agentHandle, nil)
		if r.Code != http.StatusBadRequest {
			t.Fatalf("invalid waiting = %d %s", r.Code, r.Body.String())
		}
	}
	published := f.api.request(http.MethodPut, "/v1/session/agent-status", statusBody("waiting", at, reason), f.agentHandle, nil)
	if published.Code != http.StatusOK {
		t.Fatalf("waiting = %d %s", published.Code, published.Body.String())
	}
	assertContractSchema(t, "/components/schemas/CurrentAgentStatus", published.Body.Bytes())
	var stored map[string]any
	decodeResponse(t, published, &stored)
	for _, timestamp := range []time.Time{at.Add(-time.Minute), at} {
		r := f.api.request(http.MethodPut, "/v1/session/agent-status", statusBody("busy", timestamp, nil), f.agentHandle, nil)
		var got map[string]any
		decodeResponse(t, r, &got)
		if r.Code != http.StatusOK || !reflect.DeepEqual(got, stored) {
			t.Fatalf("stale response = %d %#v, stored %#v", r.Code, got, stored)
		}
	}
	member := assertSurfaces(f.agentMember)
	activity, ok := member["activity"].(map[string]any)
	if !ok || activity["status"] != "waiting" || activity["historical"] != false {
		t.Fatalf("activity = %#v", member)
	}
	// The response and live event use the same canonical member, including
	// the historical observation and server-owned presence after close.
	if _, err := f.api.repo.CloseSession(context.Background(), credentialFromHandle(t, f.agentHandle)); err != nil {
		t.Fatal(err)
	}
	offline := assertSurfaces(f.agentMember)
	last := offline["activity"].(map[string]any)
	if offline["presence"] != "offline" || offline["last_online_at"] == nil || last["historical"] != true || last["status"] != "waiting" || last["observed_at"] != at.Format(time.RFC3339Nano) {
		t.Fatalf("offline = %#v", offline)
	}
	if r := f.api.request(http.MethodPut, "/v1/session/agent-status", statusBody("busy", at.Add(time.Second), nil), f.agentHandle, nil); r.Code == http.StatusOK {
		t.Fatalf("closed session accepted status: %s", r.Body.String())
	}
	// The breaking Member contract refuses the old merged shape.
	memberSchema := compileContractSchema(t, "/components/schemas/Member")
	for _, key := range []string{"status", "reason", "observed_at"} {
		changed := make(map[string]any, len(offline)+1)
		for key, value := range offline {
			changed[key] = value
		}
		changed[key] = "legacy"
		if err := memberSchema.Validate(changed); err == nil {
			t.Fatal(fmt.Sprintf("Member accepted legacy %s", key))
		}
	}
}
