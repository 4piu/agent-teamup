package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestRuntimeItemsHTTPWholeSurfaceAndRequestBound(t *testing.T) {
	f := newMailboxAPIFixture(t)
	at := time.Now().UTC().Format(time.RFC3339Nano)
	runtime := fmt.Sprintf(`{"harness":{"id":"codex","version":"0.162.1","observed_at":%q,"source":"codex.rollout.session_meta"},"model":{"id":"gpt-x","effort":null,"observed_at":%q,"source":"codex.rollout.turn_context"},"context":{"used_tokens":40,"window_tokens":100,"observed_at":%q,"source":"codex.rollout.token_count"},"limits":[{"bucket_id":"codex","bucket_label":null,"slot":"primary","kind":"weekly","window_minutes":10080,"used_percent":87,"resets_at":null,"observed_at":%q,"source":"codex.rollout.token_count"}],"plan":{"name":"pro","observed_at":%q,"source":"s"},"credits":{"balance":"0","has_credits":false,"unlimited":null,"observed_at":%q,"source":"s"},"session_cost":{"usd":0.1,"observed_at":%q,"source":"s"},"cwd":{"path":"/work","observed_at":%q,"source":"s"},"branch":{"name":"main","observed_at":%q,"source":"s"}}`, at, at, at, at, at, at, at, at, at)
	body := `{"status":"unknown","reason":null,"observed_at":null,"limit_hold":null,"native_support":{"start":false,"queue":true,"steer":false,"interrupt":false},"runtime":` + runtime + `}`
	assertContractSchema(t, "/components/schemas/AgentStatusRequest", []byte(body))
	// Whitespace is legal JSON and lets the test hit the exact request bound.
	padded := body + strings.Repeat(" ", maxAgentStatusBodyBytes-len(body))
	response := f.api.request(http.MethodPut, "/v1/session/agent-status", padded, f.agentHandle, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("at bound = %d %s", response.Code, response.Body.String())
	}
	assertContractSchema(t, "/components/schemas/CurrentAgentStatus", response.Body.Bytes())
	live, err := f.api.repo.ReadLiveSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var before []byte
	for _, member := range live.Members {
		if member.MemberID == f.agentMember {
			before, err = json.Marshal(member)
			if err != nil {
				t.Fatal(err)
			}
			assertCanonicalMemberSurfaces(t, f.api, f.operator, f.agentMember, before)
			assertContractSchema(t, "/components/schemas/Member", before)
		}
	}
	if before == nil {
		t.Fatal("agent missing")
	}
	response = f.api.request(http.MethodPut, "/v1/session/agent-status", padded+" ", f.agentHandle, nil)
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over bound = %d", response.Code)
	}
	assertCanonicalMemberSurfaces(t, f.api, f.operator, f.agentMember, before)
	for _, invalid := range []string{
		strings.Replace(body, `"effort":null`, `"effort":null,"historical":false`, 1),
		strings.Replace(body, `"used_tokens":40`, `"used_tokens":-1`, 1),
		strings.Replace(body, `"used_percent":87`, `"used_percent":101`, 1),
		strings.Replace(body, `"window_tokens":100,`, ``, 1),
		strings.Replace(body, at, time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339Nano), 1),
	} {
		response = f.api.request(http.MethodPut, "/v1/session/agent-status", invalid, f.agentHandle, nil)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("invalid runtime = %d %s", response.Code, response.Body.String())
		}
		assertCanonicalMemberSurfaces(t, f.api, f.operator, f.agentMember, before)
	}
}
