package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
)

func TestRoomInstructionsHTTPReadAndEditAuthority(t *testing.T) {
	f := newMailboxAPIFixture(t)
	service, _ := installHTTPBridgeFixture(t, f.api)
	const path = "/v1/room/instructions"
	if r := f.api.request(http.MethodGet, path, "", "", nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous read=%d %s", r.Code, r.Body)
	}
	for name, handle := range map[string]string{"operator": f.operator, "worker": f.agentHandle, "service": service} {
		t.Run(name, func(t *testing.T) {
			r := f.api.request(http.MethodGet, path, "", handle, nil)
			if r.Code != http.StatusOK {
				t.Fatalf("read=%d %s", r.Code, r.Body)
			}
			assertContractSchema(t, "/components/schemas/RoomInstructions", r.Body.Bytes())
			var policy roomInstructionsDocument
			decodeResponse(t, r, &policy)
			if policy.Text != testRoomInstructions || policy.RoomID != apiTestProjectID || policy.Revision != 1 || policy.AuthorRole == nil || *policy.AuthorRole != "operator" || policy.AuthorMemberID != nil || policy.UpdatedAt == nil {
				t.Fatalf("default=%+v", policy)
			}
			if name != "operator" {
				r = f.api.request(http.MethodPut, path, `{"expected_revision":1,"text":"unauthorized"}`, handle, nil)
				if r.Code != http.StatusForbidden && r.Code != http.StatusUnauthorized {
					t.Fatalf("non-operator write=%d %s", r.Code, r.Body)
				}
			}
		})
	}
	member, err := f.api.repo.GetMember(context.Background(), f.agentMember)
	if err != nil {
		t.Fatal(err)
	}
	operatorSession, err := f.api.repo.Heartbeat(context.Background(), credentialFromHandle(t, f.operator))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.api.repo.SetAgentProfile(context.Background(), chat.ActorFromSession(operatorSession), member.ID, member.Revision, chat.ProfileCoordinator); err != nil {
		t.Fatal(err)
	}
	if r := f.api.request(http.MethodGet, path, "", f.agentHandle, nil); r.Code != http.StatusOK {
		t.Fatalf("coordinator read=%d %s", r.Code, r.Body)
	}
	if r := f.api.request(http.MethodPut, path, `{"expected_revision":1,"text":"coordinator"}`, f.agentHandle, nil); r.Code != http.StatusOK {
		t.Fatalf("coordinator write=%d %s", r.Code, r.Body)
	} else {
		assertContractSchema(t, "/components/schemas/RoomInstructions", r.Body.Bytes())
		var policy roomInstructionsDocument
		decodeResponse(t, r, &policy)
		if policy.AuthorRole == nil || *policy.AuthorRole != "agent" || policy.AuthorMemberID == nil || *policy.AuthorMemberID != member.ID {
			t.Fatalf("coordinator attribution = %+v", policy)
		}
	}
	if _, err := f.api.repo.CloseSession(context.Background(), credentialFromHandle(t, f.agentHandle)); err != nil {
		t.Fatal(err)
	}
	if r := f.api.request(http.MethodGet, path, "", f.agentHandle, nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("closed read=%d %s", r.Code, r.Body)
	}
}

func TestRoomInstructionsHTTPStrictCASAndUninitialized(t *testing.T) {
	f := newAPIFixture(t, nil)
	operator, human := bootstrapOperator(t, f, true)
	const path = "/v1/room/instructions"
	for _, body := range []string{`{}`, `{"expected_revision":null,"text":"x"}`, `{"expected_revision":1,"text":null}`, `{"expected_revision":-1,"text":"x"}`, `{"expected_revision":9223372036854775807,"text":"x"}`, `{"expected_revision":1.5,"text":"x"}`, `{"expected_revision":1,"text":"x","extra":1}`, `{"expected_revision":1,"text":"x","text":"y"}`, `{"expected_revision":1,"text":"   "}`, string([]byte{'{', '"', 't', 'e', 'x', 't', '"', ':', '"', 0xff, '"', '}'})} {
		r := f.request(http.MethodPut, path, body, operator, nil)
		if r.Code != http.StatusBadRequest {
			t.Fatalf("invalid body=%q status=%d %s", body, r.Code, r.Body)
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		if r := f.request(method, path+"?unexpected=1", `{"expected_revision":1,"text":"x"}`, operator, nil); r.Code != http.StatusBadRequest {
			t.Fatalf("query %s=%d %s", method, r.Code, r.Body)
		}
	}
	if r := f.request(http.MethodPost, path, `{}`, operator, nil); r.Code != http.StatusMethodNotAllowed {
		t.Fatalf("method=%d %s", r.Code, r.Body)
	}
	if _, err := f.store.DB().Exec("DELETE FROM room_instructions"); err != nil {
		t.Fatal(err)
	}
	r := f.request(http.MethodGet, path, "", operator, nil)
	assertContractSchema(t, "/components/schemas/RoomInstructions", r.Body.Bytes())
	var uninitialized roomInstructionsDocument
	decodeResponse(t, r, &uninitialized)
	if r.Code != http.StatusOK || uninitialized.Revision != 0 || uninitialized.Text != "" || uninitialized.AuthorRole != nil || uninitialized.AuthorMemberID != nil || uninitialized.UpdatedAt != nil {
		t.Fatalf("uninitialized=%d %s", r.Code, r.Body)
	}
	r = f.request(http.MethodPut, path, `{"expected_revision":0,"text":"Owner text"}`, operator, nil)
	var first roomInstructionsDocument
	decodeResponse(t, r, &first)
	if r.Code != http.StatusOK || first.Revision != 1 || first.AuthorMemberID == nil || *first.AuthorMemberID != human {
		t.Fatalf("initialize=%d %s", r.Code, r.Body)
	}
	assertContractSchema(t, "/components/schemas/RoomInstructions", r.Body.Bytes())
	if r := f.request(http.MethodPut, path, `{"expected_revision":0,"text":"stale"}`, operator, nil); r.Code != http.StatusConflict || errorCode(t, r) != "revision_conflict" {
		t.Fatalf("stale CAS=%d %s", r.Code, r.Body)
	}
	unattached, _ := bootstrapOperator(t, f, false)
	r = f.request(http.MethodPut, path, `{"expected_revision":1,"text":""}`, unattached, nil)
	var clear roomInstructionsDocument
	decodeResponse(t, r, &clear)
	if r.Code != http.StatusOK || clear.Text != "" || clear.Revision != 2 || clear.AuthorMemberID != nil || clear.AuthorRole == nil || *clear.AuthorRole != "operator" {
		t.Fatalf("clear=%d %s", r.Code, r.Body)
	}
}

func TestRoomInstructionsHTTPWholeEscapedEnvelope(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	operator, _ := bootstrapOperator(t, f, true)
	text := strings.Repeat("\x00", chat.MaxRoomInstructionBytes)
	body := `{"expected_revision":1,"text":"` + strings.Repeat(`\u0000`, chat.MaxRoomInstructionBytes) + `"}`
	if len(body) <= maxRequestBodyBytes {
		t.Fatal("fixture must cross the generic body limit")
	}
	// Pin the route-specific guard and accept a maximum-text request with layout
	// right up to that guard, proving no smaller generic guard runs first.
	if maxRoomInstructionBodyBytes != 394291 {
		t.Fatalf("request guard=%d", maxRoomInstructionBodyBytes)
	}
	padded := body + strings.Repeat(" ", maxRoomInstructionBodyBytes-len(body))
	r := f.request(http.MethodPut, "/v1/room/instructions", padded, operator, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("fully escaped PUT=%d %s", r.Code, r.Body)
	}
	var changed roomInstructionsDocument
	decodeResponse(t, r, &changed)
	if changed.Text != text {
		t.Fatalf("truncated text: %d", len(changed.Text))
	}
	if r := f.request(http.MethodPut, "/v1/room/instructions", padded+" ", operator, nil); r.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over-envelope=%d %s", r.Code, r.Body)
	}
	r = f.request(http.MethodGet, "/v1/room/instructions", "", operator, nil)
	var read roomInstructionsDocument
	decodeResponse(t, r, &read)
	if r.Code != http.StatusOK || read.Text != text || len(r.Body.Bytes()) > 393425 {
		t.Fatalf("full GET=%d bytes=%d text=%d", r.Code, r.Body.Len(), len(read.Text))
	}
	tooLong, _ := json.Marshal(map[string]any{"expected_revision": 2, "text": text + "x"})
	if r := f.request(http.MethodPut, "/v1/room/instructions", string(tooLong), operator, nil); r.Code != http.StatusBadRequest {
		t.Fatalf("oversized decoded text=%d %s", r.Code, r.Body)
	}
	// Full current text also survives the enrollment/bootstrap envelopes;
	// success must not require a later agent fetch to recover a truncated body.
	joined := f.request(http.MethodPost, "/v1/sessions/agent:join", joinBody, "", nil)
	var join agentJoinResponse
	decodeResponse(t, joined, &join)
	if joined.Code != http.StatusOK || join.RoomInstructions == nil || join.RoomInstructions.Text != text || join.RoomInstructions.Revision != 2 {
		t.Fatalf("large first-join policy: status=%d", joined.Code)
	}
	attached := f.request(http.MethodPost, "/v1/sessions/agent", joinBootstrapBody, "", nil)
	var bootstrap agentBootstrapResponse
	decodeResponse(t, attached, &bootstrap)
	if attached.Code != http.StatusCreated || bootstrap.RoomInstructions.Text != text || bootstrap.RoomInstructions.Revision != 2 {
		t.Fatalf("large bootstrap policy: status=%d bytes=%d", attached.Code, len(bootstrap.RoomInstructions.Text))
	}
	// Pin actual fixed fields via the same DTO and encoder as HTTP, at maxima.
	role, member, stamp := "operator", "mem_00000000000000000000000000", "9999-12-31T23:59:59.999999999Z"
	maximum := roomInstructionsDocument{RoomID: apiTestProjectID, Text: text, Revision: math.MaxInt64, AuthorRole: &role, AuthorMemberID: &member, UpdatedAt: &stamp}
	var encoded bytes.Buffer
	if err := json.NewEncoder(&encoded).Encode(maximum); err != nil {
		t.Fatal(err)
	}
	if encoded.Len() != 393425 {
		t.Fatalf("actual maximum HTTP response=%d", encoded.Len())
	}
	requestFixed := fmt.Sprintf(`{"expected_revision":%d,"text":""}`, int64(math.MaxInt64-1))
	if len(requestFixed) != 51 {
		t.Fatalf("request fixed envelope=%d", len(requestFixed))
	}
}

func TestRoomInstructionsHTTPJoinRetryAndCurrentContexts(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	operator, _ := bootstrapOperator(t, f, true)
	joined := f.request(http.MethodPost, "/v1/sessions/agent:join", joinBody, "", nil)
	if joined.Code != http.StatusOK {
		t.Fatalf("join=%d %s", joined.Code, joined.Body)
	}
	assertContractSchema(t, "/components/schemas/AgentJoinResponse", joined.Body.Bytes())
	var first agentJoinResponse
	decodeResponse(t, joined, &first)
	if first.RoomInstructions == nil || first.RoomInstructions.Revision != 1 {
		t.Fatalf("first policy=%+v", first.RoomInstructions)
	}
	changed := f.request(http.MethodPut, "/v1/room/instructions", `{"expected_revision":1,"text":"Current policy for retry"}`, operator, nil)
	if changed.Code != http.StatusOK {
		t.Fatalf("policy edit=%d %s", changed.Code, changed.Body)
	}
	retry := f.request(http.MethodPost, "/v1/sessions/agent:join", joinBody, "", nil)
	var replay agentJoinResponse
	decodeResponse(t, retry, &replay)
	if retry.Code != http.StatusOK || !replay.Replayed || replay.Member.ID != first.Member.ID || *replay.EnrollmentRevision != *first.EnrollmentRevision || replay.RoomInstructions == nil || replay.RoomInstructions.Revision != 2 || replay.RoomInstructions.Text != "Current policy for retry" {
		t.Fatalf("join retry=%d %s", retry.Code, retry.Body)
	}
	assertContractSchema(t, "/components/schemas/AgentJoinResponse", retry.Body.Bytes())
	attached := f.request(http.MethodPost, "/v1/sessions/agent", joinBootstrapBody, "", nil)
	var bootstrap agentBootstrapResponse
	decodeResponse(t, attached, &bootstrap)
	if attached.Code != http.StatusCreated || bootstrap.RoomInstructions.Revision != 2 {
		t.Fatalf("bootstrap=%d %s", attached.Code, attached.Body)
	}
	assertContractSchema(t, "/components/schemas/AgentBootstrapResponse", attached.Body.Bytes())
	snapshot := f.request(http.MethodGet, "/v1/snapshot", "", bootstrap.SessionHandle, nil)
	var current snapshotDocument
	decodeResponse(t, snapshot, &current)
	if snapshot.Code != http.StatusOK || current.RoomInstructions.Text != "Current policy for retry" || current.RoomInstructions.Revision != 2 {
		t.Fatalf("snapshot=%d %s", snapshot.Code, snapshot.Body)
	}
	assertContractSchema(t, "/components/schemas/Snapshot", snapshot.Body.Bytes())
	if _, err := f.repo.CloseSession(context.Background(), credentialFromHandle(t, bootstrap.SessionHandle)); err != nil {
		t.Fatal(err)
	}
	reattached := f.request(http.MethodPost, "/v1/sessions/agent", joinBootstrapBody, "", nil)
	var again agentBootstrapResponse
	decodeResponse(t, reattached, &again)
	if reattached.Code != http.StatusCreated || again.Member.ID != bootstrap.Member.ID || again.RoomInstructions.Revision != 2 {
		t.Fatalf("reattach=%d %s", reattached.Code, reattached.Body)
	}
	events, err := f.repo.ListPublicEvents(context.Background(), chat.EventViewer{}, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	enrolls, edits := 0, 0
	for _, event := range events.Events {
		if event.EventType == "member.enrolled" {
			enrolls++
		}
		if event.EventType == "room.instructions.updated" {
			edits++
			wire, _ := json.Marshal(durableEventDocument(event))
			assertContractSchema(t, "/components/schemas/PublicDurableEvent", wire)
			if bytes.Contains(wire, []byte("Current policy")) || event.ResourceID != apiTestProjectID {
				t.Fatalf("event envelope=%s", wire)
			}
		}
	}
	// One event records the seeded policy at start; one is the edit.
	if enrolls != 1 || edits != 2 {
		t.Fatalf("events enrolls=%d edits=%d", enrolls, edits)
	}
}

func TestRoomInstructionsOpenAPIWirePins(t *testing.T) {
	data, err := os.ReadFile("../../protocol/openapi-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	schemas := root["components"].(map[string]any)["schemas"].(map[string]any)
	policy := schemas["RoomInstructions"].(map[string]any)
	if policy["additionalProperties"] != false || len(policy["required"].([]any)) != 6 || len(policy["properties"].(map[string]any)) != 6 {
		t.Fatalf("policy schema=%#v", policy)
	}
	text := policy["properties"].(map[string]any)["text"].(map[string]any)
	if text["x-teamup-max-utf8-bytes"] != float64(chat.MaxRoomInstructionBytes) {
		t.Fatalf("text bound=%#v", text)
	}
	for _, name := range []string{"AgentBootstrapResponse", "AgentJoinResponse", "Snapshot"} {
		schema := schemas[name].(map[string]any)
		if !containsJSONText(schema["required"].([]any), "room_instructions") {
			t.Fatalf("%s lacks current policy", name)
		}
	}
	if !bytes.Contains(data, []byte(`"room.instructions.updated"`)) {
		t.Fatal("event absent from OpenAPI")
	}
	// Attribution uses UTC timestamps, not local time or nullable omission.
	value := roomInstructionsToDocument(chat.RoomInstructions{RoomID: apiTestProjectID, Revision: 1, AuthorRole: "system", UpdatedAt: time.Date(2026, 10, 16, 1, 2, 3, 0, time.FixedZone("offset", 3600))})
	if value.UpdatedAt == nil || *value.UpdatedAt != "2026-10-16T00:02:03Z" {
		t.Fatalf("timestamp=%+v", value)
	}
}
