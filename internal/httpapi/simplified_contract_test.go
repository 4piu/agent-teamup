package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"reflect"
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

func TestMailboxExamplesMatchOpenAPI(t *testing.T) {
	data, err := os.ReadFile("testdata/mailbox-examples.json")
	if err != nil {
		t.Fatal(err)
	}
	var examples map[string]json.RawMessage
	if err := json.Unmarshal(data, &examples); err != nil {
		t.Fatal(err)
	}
	for name, pointer := range map[string]string{
		"send_request":         "/components/requestBodies/MessageCreate/content/application~1json/schema",
		"admission_response":   "/components/schemas/MessageAdmissionResponse",
		"untracked_message":    "/components/schemas/Message",
		"inbox_page":           "/components/schemas/InboxPage",
		"inbox_summary":        "/components/schemas/InboxSummary",
		"acknowledge_response": "/components/schemas/AcknowledgeResponse",
	} {
		t.Run(name, func(t *testing.T) { assertContractSchema(t, pointer, examples[name]) })
	}
}
func TestHTTPRoomPauseWithoutHostAndCanonicalProjection(t *testing.T) {
	f := newMailboxAPIFixture(t)
	path := "/v1/workers/" + f.agentMember + "/commands"
	pause := `{"kind":"pause","args":{},"idempotency_key":"byoc-pause"}`
	r := f.api.request(http.MethodPost, path, pause, f.operator, nil)
	if r.Code != http.StatusCreated {
		t.Fatalf("operator pause=%d %s", r.Code, r.Body.String())
	}
	var command chat.WorkerCommand
	decodeResponse(t, r, &command)
	if command.Kind != "pause" || command.State != "done" {
		t.Fatalf("pause command=%+v", command)
	}
	// Pause gates wake-ups only: a message is still admitted unread.
	queued := admitMailboxMessage(t, f, "paused-send")
	if queued.Message.ReadState[0].State != chat.EntryUnread {
		t.Fatalf("paused admission=%#v", queued)
	}
	r = f.api.request(http.MethodPost, path, pause, f.operator, nil)
	var replay chat.WorkerCommand
	decodeResponse(t, r, &replay)
	if r.Code != http.StatusCreated || replay.CommandID != command.CommandID {
		t.Fatalf("pause replay=%d %s", r.Code, r.Body.String())
	}
	memberPath := "/v1/members/" + f.agentMember
	r = f.api.request(http.MethodGet, memberPath, "", f.operator, nil)
	assertContractSchema(t, "/components/schemas/Member", r.Body.Bytes())
	var member memberDocument
	decodeResponse(t, r, &member)
	if member.MailPaused == nil || !*member.MailPaused || member.Activity == nil || member.Activity.Status != "idle" || member.Membership != "active" || member.ControlMode == nil || *member.ControlMode != "byoc" {
		t.Fatalf("member=%#v", member)
	}
	r = f.api.request(http.MethodPost, path, `{"kind":"resume","args":{},"idempotency_key":"byoc-resume"}`, f.operator, nil)
	if r.Code != http.StatusCreated {
		t.Fatalf("operator resume=%d %s", r.Code, r.Body.String())
	}
	r = f.api.request(http.MethodGet, memberPath, "", f.operator, nil)
	decodeResponse(t, r, &member)
	if member.MailPaused == nil || *member.MailPaused {
		t.Fatalf("resumed member=%+v", member)
	}
}
