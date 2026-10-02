package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

func assertCanonicalMemberSurfaces(t *testing.T, f *apiFixture, handle, memberID string, liveJSON []byte) {
	t.Helper()
	get := f.request(http.MethodGet, "/v1/members/"+memberID, "", handle, nil)
	if get.Code != http.StatusOK {
		t.Fatal(get.Body.String())
	}
	assertContractSchema(t, "/components/schemas/Member", get.Body.Bytes())
	var expected map[string]any
	decodeResponse(t, get, &expected)
	var live map[string]any
	if err := json.Unmarshal(liveJSON, &live); err != nil {
		t.Fatal(err)
	}
	assertContractSchema(t, "/components/schemas/Member", liveJSON)
	if !reflect.DeepEqual(expected, live) {
		t.Fatalf("SSE/get member drift: get=%#v SSE=%#v", expected, live)
	}
	list := f.request(http.MethodGet, "/v1/members", "", handle, nil)
	var roster struct {
		Members []map[string]any `json:"members"`
	}
	decodeResponse(t, list, &roster)
	snapshot := f.request(http.MethodGet, "/v1/snapshot", "", handle, nil)
	var view struct {
		Members []map[string]any `json:"members"`
		Live    struct {
			Members []map[string]any `json:"members"`
		} `json:"live"`
	}
	decodeResponse(t, snapshot, &view)
	for name, members := range map[string][]map[string]any{"list": roster.Members, "snapshot": view.Members, "snapshot-live": view.Live.Members} {
		found := false
		for _, member := range members {
			if member["id"] == memberID {
				found = true
				if !reflect.DeepEqual(expected, member) {
					t.Fatalf("%s/get member drift: get=%#v actual=%#v", name, expected, member)
				}
			}
		}
		if !found {
			t.Fatalf("%s missing member %s", name, memberID)
		}
	}
}

func assertContractSchema(t *testing.T, pointer string, data []byte) {
	t.Helper()
	schema := compileContractSchema(t, pointer)
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(value); err != nil {
		t.Fatalf("%s: %v; body=%s", pointer, err, data)
	}
}

func compileContractSchema(t *testing.T, pointer string) *jsonschema.Schema {
	t.Helper()
	data, err := os.ReadFile("../../protocol/openapi-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	if err := compiler.AddResource("urn:teamup:http-contract", value); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("urn:teamup:http-contract#" + pointer)
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

func TestSimplifiedTargetExamplesMatchOpenAPI(t *testing.T) {
	data, err := os.ReadFile("../../dev-notes/implementation/51-simplified-messaging-examples.json")
	if err != nil {
		t.Fatal(err)
	}
	var examples map[string]json.RawMessage
	if err := json.Unmarshal(data, &examples); err != nil {
		t.Fatal(err)
	}
	for name, pointer := range map[string]string{
		"send_request":                       "/components/requestBodies/MessageCreate/content/application~1json/schema",
		"offline_queue_response":             "/components/schemas/MessageAdmissionResponse",
		"priority_steered_response":          "/components/schemas/MessageAdmissionResponse",
		"receipt_wait_ended_response":        "/components/schemas/MessageAdmissionResponse",
		"backlog_start_request":              "/components/schemas/StartDeliveryInputRequest",
		"backlog_start_response":             "/components/schemas/DeliveryInputResponse",
		"backlog_messages_page":              "/components/schemas/DeliveryInputPage",
		"backlog_finish_request":             "/components/schemas/FinishDeliveryInputRequest",
		"backlog_finish_response":            "/components/schemas/DeliveryInputResponse",
		"pause_superseded_handback_request":  "/components/schemas/FinishDeliveryInputRequest",
		"pause_superseded_handback_response": "/components/schemas/DeliveryInputResponse",
	} {
		t.Run(name, func(t *testing.T) { assertContractSchema(t, pointer, examples[name]) })
	}
}

func TestFinishPriorityProofOpenAPIMatrix(t *testing.T) {
	schema := compileContractSchema(t, "/components/schemas/FinishDeliveryInputRequest")
	for _, tc := range []struct {
		name, outcome, boundary, action, effect string
		valid                                   bool
	}{
		{"steer proved", "succeeded", "steered", "steer", "applied", true},
		{"interrupt proved", "succeeded", "interrupted_and_accepted", "interrupt", "applied", true},
		{"interrupt queued", "succeeded", "native_queue", "interrupt", "applied", true},
		{"interrupt deferred", "deferred", "no_input_effect", "interrupt", "applied", true},
		{"interrupt failed", "failed", "no_input_effect", "interrupt", "applied", true},
		{"interrupt input uncertain", "outcome_unknown", "unknown", "interrupt", "applied", true},
		{"priority uncertain", "outcome_unknown", "unknown", "steer", "unknown", true},
		{"uncertain not succeeded", "succeeded", "accepted", "steer", "unknown", false},
		{"uncertain not deferred", "deferred", "no_input_effect", "interrupt", "unknown", false},
		{"uncertain not failed", "failed", "no_input_effect", "interrupt", "unknown", false},
		{"steer requires proof", "succeeded", "accepted", "steer", "applied", false},
		{"steer cannot defer", "deferred", "no_input_effect", "steer", "applied", false},
		{"interrupt accepted missing proof", "succeeded", "accepted", "interrupt", "applied", false},
		{"none not applied", "succeeded", "accepted", "none", "applied", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reason any
			if tc.outcome != "succeeded" {
				reason = map[string]any{"code": "native_busy", "summary": "Native proof unavailable", "retry_at": nil}
			}
			body := map[string]any{
				"expected_revision": 1, "outcome": tc.outcome, "boundary": tc.boundary,
				"reason": reason, "native_correlation": nil,
				"priority_result": map[string]any{"action": tc.action, "outcome": tc.effect, "reason": nil},
			}
			if err := schema.Validate(body); (err == nil) != tc.valid {
				t.Fatalf("valid=%t schema error=%v body=%#v", tc.valid, err, body)
			}
		})
	}
}

func TestDeliveryFenceHTTPOperatorWithoutManagerAndCanonicalProjection(t *testing.T) {
	f := newDeliveryAPIFixture(t)
	path := "/v1/members/" + f.agentMember
	pause := `{"expected_revision":0,"operation_token":"byoc-pause"}`
	r := f.api.request(http.MethodPost, path+":fence-deliveries", pause, f.operator, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("operator pause=%d %s", r.Code, r.Body.String())
	}
	queued := admitDeliveryMessage(t, f, "paused-send")
	if !queued.RecipientResults[0].Recipient.DeliveryPaused || queued.RecipientResults[0].Recipient.Status != "idle" {
		t.Fatalf("paused projection=%#v", queued.RecipientResults[0])
	}
	r = f.api.request(http.MethodPost, path+":fence-deliveries", pause, f.operator, nil)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"replayed":true`) {
		t.Fatalf("pause replay=%d %s", r.Code, r.Body.String())
	}
	r = f.api.request(http.MethodGet, path, "", f.operator, nil)
	assertContractSchema(t, "/components/schemas/Member", r.Body.Bytes())
	var member memberDocument
	decodeResponse(t, r, &member)
	if !member.DeliveryPaused || member.Status != "idle" || member.Membership != "active" || member.ControlMode == nil || *member.ControlMode != "byoc" {
		t.Fatalf("member=%#v", member)
	}
	r = f.api.request(http.MethodPost, path+":release-deliveries", `{"expected_revision":1,"operation_token":"byoc-pause"}`, f.operator, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("operator resume=%d %s", r.Code, r.Body.String())
	}
	input := startBacklog(t, f, "after-resume")
	if input.DeliveryCount != 1 {
		t.Fatalf("same Pause replay erased later pending: %#v", input)
	}
}

func TestQueueClearHTTPKeyedReplayExcludesExecutionAndPreservesLaterArrival(t *testing.T) {
	f := newDeliveryAPIFixture(t)
	first := admitDeliveryMessage(t, f, "executing-before-clear")
	input := startBacklog(t, f, "executing-input")
	second := admitDeliveryMessage(t, f, "pending-before-clear")
	path := "/v1/members/" + f.agentMember + "/queue:clear"
	r := f.api.request(http.MethodPost, path, "", f.agentHandle, map[string]string{"Idempotency-Key": "agent-clear"})
	if r.Code != http.StatusForbidden {
		t.Fatalf("agent clear=%d %s", r.Code, r.Body.String())
	}
	r = f.api.request(http.MethodPost, path, "", f.operator, nil)
	if r.Code != http.StatusBadRequest {
		t.Fatalf("missing clear key=%d %s", r.Code, r.Body.String())
	}
	r = f.api.request(http.MethodPost, path, `{"unknown":true}`, f.operator, map[string]string{"Idempotency-Key": "clear"})
	if r.Code != http.StatusBadRequest {
		t.Fatalf("clear nonempty body=%d %s", r.Code, r.Body.String())
	}
	r = f.api.request(http.MethodPost, path, `{}`, f.operator, map[string]string{"Idempotency-Key": "clear"})
	if r.Code != http.StatusOK {
		t.Fatalf("clear=%d %s", r.Code, r.Body.String())
	}
	assertContractSchema(t, "/components/schemas/ClearQueueResponse", r.Body.Bytes())
	var original chat.ClearQueueResult
	decodeResponse(t, r, &original)
	if original.CancelledCount != 1 || len(original.CancelledDeliveryIDs) != 1 || original.CancelledDeliveryIDs[0] != *second.RecipientResults[0].DeliveryID || original.ExcludedExecutingCount != 1 {
		t.Fatalf("clear=%#v", original)
	}
	third := admitDeliveryMessage(t, f, "after-clear")
	r = f.api.request(http.MethodPost, path, "", f.operator, map[string]string{"Idempotency-Key": "clear"})
	var replay chat.ClearQueueResult
	decodeResponse(t, r, &replay)
	if r.Code != http.StatusOK || !replay.Replayed || replay.CancelledCount != 1 || replay.CancelledDeliveryIDs[0] != original.CancelledDeliveryIDs[0] {
		t.Fatalf("replay=%d %#v", r.Code, replay)
	}
	for id, want := range map[string]chat.DeliveryState{*first.RecipientResults[0].DeliveryID: chat.DeliveryExecuting, *third.RecipientResults[0].DeliveryID: chat.DeliveryPending} {
		v, err := f.api.repo.GetDelivery(context.Background(), id)
		if err != nil || v.State != want {
			t.Fatalf("delivery %s=%#v err=%v", id, v, err)
		}
	}
	r = f.api.request(http.MethodPost, "/v1/delivery-inputs/"+input.ID+":finish", acceptedInputProof, f.agentHandle, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("finish after clear=%d %s", r.Code, r.Body.String())
	}
}

func TestDeliveryInputHTTPCurrentRecipientAuthorizationAndSchema(t *testing.T) {
	f := newDeliveryAPIFixture(t)
	admitDeliveryMessage(t, f, "schema-input")
	input := startBacklog(t, f, "schema-input-start")
	other, _ := bootstrapTestAgent(t, f.api, "other-input-recipient")
	for _, r := range []struct{ method, path, body string }{
		{http.MethodGet, "/v1/delivery-inputs/" + input.ID + "/messages", ""},
		{http.MethodPost, "/v1/delivery-inputs/" + input.ID + ":finish", acceptedInputProof},
	} {
		response := f.api.request(r.method, r.path, r.body, other, nil)
		if response.Code != http.StatusForbidden {
			t.Fatalf("other recipient=%d %s", response.Code, response.Body.String())
		}
	}
	r := f.api.request(http.MethodGet, "/v1/delivery-inputs/"+input.ID+"/messages?after_index=0&limit=1", "", f.agentHandle, nil)
	assertContractSchema(t, "/components/schemas/DeliveryInputPage", r.Body.Bytes())
	for _, query := range []string{"after_index=-1", "after_index=", "limit=0", "limit=101", "limit=1&limit=2", "unknown=1"} {
		r = f.api.request(http.MethodGet, "/v1/delivery-inputs/"+input.ID+"/messages?"+query, "", f.agentHandle, nil)
		if r.Code != http.StatusBadRequest {
			t.Fatalf("page query %s=%d %s", query, r.Code, r.Body.String())
		}
	}
	for _, body := range []string{
		`{"expected_revision":1,"outcome":"succeeded","boundary":"steered","reason":null,"priority_result":null,"native_correlation":null}`,
		`{"expected_revision":1,"outcome":"deferred","boundary":"accepted","reason":null,"priority_result":null,"native_correlation":null}`,
		`{"expected_revision":1,"outcome":"failed","boundary":"no_input_effect","reason":{"code":"native_failed","summary":"No effect","retry_at":null},"priority_result":{"action":"interrupt","outcome":"unknown","reason":null},"native_correlation":null}`,
		`{"expected_revision":1,"outcome":"succeeded","boundary":"accepted","reason":null,"priority_result":{"action":"steer","outcome":"applied","reason":null},"native_correlation":null}`,
		`{"expected_revision":1,"outcome":"succeeded","boundary":"accepted","method_id":"old"}`,
	} {
		r = f.api.request(http.MethodPost, "/v1/delivery-inputs/"+input.ID+":finish", body, f.agentHandle, nil)
		if r.Code != http.StatusBadRequest {
			t.Fatalf("invalid finish=%d %s", r.Code, r.Body.String())
		}
	}
	r = f.api.request(http.MethodPost, "/v1/delivery-inputs/"+input.ID+":finish", acceptedInputProof, f.agentHandle, nil)
	assertContractSchema(t, "/components/schemas/DeliveryInputResponse", r.Body.Bytes())
	if response := f.api.request(http.MethodGet, "/v1/delivery-inputs/"+input.ID+"/messages", "", f.agentHandle, nil); response.Code != http.StatusConflict {
		t.Fatalf("finished pages=%d %s", response.Code, response.Body.String())
	}
	closed := f.api.request(http.MethodDelete, "/v1/session", "", f.agentHandle, nil)
	if closed.Code != http.StatusNoContent {
		t.Fatal(closed.Body.String())
	}
	replacement, id := bootstrapTestAgent(t, f.api, "delivery-agent")
	if id != f.agentMember {
		t.Fatal("changed same-ID member")
	}
	r = f.api.request(http.MethodPost, "/v1/delivery-inputs/"+input.ID+":finish", acceptedInputProof, replacement, nil)
	if r.Code != http.StatusForbidden && r.Code != http.StatusConflict {
		t.Fatalf("replacement finish=%d %s", r.Code, r.Body.String())
	}
	r = f.api.request(http.MethodPost, "/v1/delivery-inputs/"+input.ID+":finish", acceptedInputProof, f.agentHandle, nil)
	if r.Code != http.StatusUnauthorized {
		t.Fatalf("revoked finish=%d %s", r.Code, r.Body.String())
	}
}

func TestDeletedInputHTTPReplayIsConsumedAndContainsNoPurgedContent(t *testing.T) {
	f := newDeliveryAPIFixture(t)
	created := f.api.request(http.MethodPost, "/v1/channels", `{"name":"purged input"}`, f.operator, map[string]string{"Idempotency-Key": "purged-channel"})
	if created.Code != http.StatusCreated {
		t.Fatal(created.Body.String())
	}
	var channel channelDocument
	decodeResponse(t, created, &channel)
	f.channelID = channel.ID
	admission := admitDeliveryMessage(t, f, "secret-purged-content")
	input := startBacklog(t, f, "purged-start")
	finished := f.api.request(http.MethodPost, "/v1/delivery-inputs/"+input.ID+":finish", acceptedInputProof, f.agentHandle, nil)
	if finished.Code != http.StatusOK {
		t.Fatal(finished.Body.String())
	}
	deleted := f.api.request(http.MethodPost, "/v1/channels/"+channel.ID+":delete", `{"expected_revision":1}`, f.operator, nil)
	if deleted.Code != http.StatusOK {
		t.Fatalf("delete=%d %s", deleted.Code, deleted.Body.String())
	}
	for _, r := range []struct {
		method, path, body string
		headers            map[string]string
	}{
		{http.MethodGet, "/v1/delivery-inputs/" + input.ID + "/messages", "", nil},
		{http.MethodPost, "/v1/delivery-inputs/" + input.ID + ":finish", acceptedInputProof, nil},
		{http.MethodPost, "/v1/session/delivery-inputs:start", `{"kind":"backlog"}`, map[string]string{"Idempotency-Key": "purged-start"}},
	} {
		response := f.api.request(r.method, r.path, r.body, f.agentHandle, r.headers)
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"input_consumed"`) {
			t.Fatalf("consumed %s=%d %s", r.path, response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), "secret-purged-content") || strings.Contains(response.Body.String(), admission.Message.ID) {
			t.Fatalf("purged content replayed: %s", response.Body.String())
		}
		assertContractSchema(t, "/components/schemas/Error", response.Body.Bytes())
	}
}
