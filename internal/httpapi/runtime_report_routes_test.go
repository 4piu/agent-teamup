package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestRuntimeReportDetailsHTTPContractAndMemberSurfaces(t *testing.T) {
	f := newMailboxAPIFixture(t)
	at := time.Now().UTC()
	item := func(fields map[string]any) map[string]any {
		fields["observed_at"], fields["source"] = at, "native.hook"
		return fields
	}
	runtime := map[string]any{
		"subagents":  item(map[string]any{"running": 3}),
		"compaction": item(map[string]any{"in_progress": nil, "last_finished_at": at.Add(-time.Minute)}),
		"title":      item(map[string]any{"text": strings.Repeat("界", 256), "kind": nil}),
	}
	request := map[string]any{"status": "unknown", "observed_at": nil, "reason": nil,
		"limit_hold": nil, "native_support": map[string]bool{"start": false, "queue": true, "steer": false, "interrupt": false}, "runtime": runtime}
	encode := func() []byte {
		t.Helper()
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	body := encode()
	assertContractSchema(t, "/components/schemas/AgentStatusRequest", body)
	r := f.api.request(http.MethodPut, "/v1/session/agent-status", string(body), f.agentHandle, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("publish: %d %s", r.Code, r.Body.String())
	}
	assertContractSchema(t, "/components/schemas/CurrentAgentStatus", r.Body.Bytes())
	assertSurfaces := func(historical bool) []byte {
		t.Helper()
		live, err := f.api.repo.ReadLiveSnapshot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, member := range live.Members {
			if member.MemberID != f.agentMember {
				continue
			}
			data, err := json.Marshal(member)
			if err != nil {
				t.Fatal(err)
			}
			assertContractSchema(t, "/components/schemas/Member", data)
			assertCanonicalMemberSurfaces(t, f.api, f.operator, f.agentMember, data)
			var doc struct {
				Runtime map[string]any `json:"runtime"`
			}
			if err := json.Unmarshal(data, &doc); err != nil {
				t.Fatal(err)
			}
			for _, group := range []string{"subagents", "compaction", "title"} {
				fields := doc.Runtime[group].(map[string]any)
				if fields["historical"] != historical || fields["observed_at"] != at.Format(time.RFC3339Nano) {
					t.Fatalf("%s evidence: %s", group, data)
				}
			}
			return data
		}
		t.Fatal("missing member")
		return nil
	}
	before := assertSurfaces(false)
	for _, invalid := range []struct {
		group, field string
		value        any
	}{
		{"subagents", "running", -1}, {"subagents", "running", 0.5},
		{"compaction", "in_progress", "true"}, {"compaction", "last_finished_at", "not-a-date"},
		{"title", "text", strings.Repeat("界", 257)}, {"title", "text", ""}, {"title", "kind", "goal"},
		{"title", "historical", false},
	} {
		fields := runtime[invalid.group].(map[string]any)
		old, present := fields[invalid.field]
		fields[invalid.field] = invalid.value
		r = f.api.request(http.MethodPut, "/v1/session/agent-status", string(encode()), f.agentHandle, nil)
		if present {
			fields[invalid.field] = old
		} else {
			delete(fields, invalid.field)
		}
		if r.Code != http.StatusBadRequest {
			t.Fatalf("invalid %s.%s: %d %s", invalid.group, invalid.field, r.Code, r.Body.String())
		}
		assertCanonicalMemberSurfaces(t, f.api, f.operator, f.agentMember, before)
	}
	// A dated removal is an item, not a missing or cleared runtime document.
	runtime["title"] = map[string]any{"text": nil, "kind": nil, "observed_at": at.Add(time.Millisecond), "source": "native.hook"}
	r = f.api.request(http.MethodPut, "/v1/session/agent-status", string(encode()), f.agentHandle, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("removal: %d %s", r.Code, r.Body.String())
	}
	assertContractSchema(t, "/components/schemas/CurrentAgentStatus", r.Body.Bytes())
	var response struct {
		Runtime map[string]any `json:"runtime"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	title := response.Runtime["title"].(map[string]any)
	if title["text"] != nil || title["kind"] != nil {
		t.Fatal("removal lost")
	}
	// Session retirement makes each retained item historical without clearing it.
	if _, err := f.api.repo.CloseSession(context.Background(), credentialFromHandle(t, f.agentHandle)); err != nil {
		t.Fatal(err)
	}
	live, err := f.api.repo.ReadLiveSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range live.Members {
		if member.MemberID != f.agentMember {
			continue
		}
		data, _ := json.Marshal(member)
		assertCanonicalMemberSurfaces(t, f.api, f.operator, f.agentMember, data)
		assertContractSchema(t, "/components/schemas/Member", data)
		var doc struct {
			Runtime map[string]any `json:"runtime"`
		}
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		for _, group := range []string{"subagents", "compaction", "title"} {
			if doc.Runtime[group].(map[string]any)["historical"] != true {
				t.Fatalf("offline %s: %s", group, data)
			}
		}
	}
}
