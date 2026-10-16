package hold

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
	"github.com/4piu/agent-teamup/internal/settings"
)

const holdQAMember = "mem_00000000000000000000000004"

// The managed hold passes a send with question_batch and the three Q&A tools
// through to the core unchanged, and a send without one exactly as before.
func TestManagedHoldForwardsQuestionBatchSendAndTools(t *testing.T) {
	wire := roomtest.NewWire()
	wire.Set("qa", "POST", "/v1/sessions/agent", roomtest.Reply{Status: 201, Body: `{"session_handle":"hold-qa","session":{"id":"ses_qa"},"member":{"id":"` + holdQAMember + `","authority_epoch":1},"channel_ids":[],"instructions":[]}`})
	wire.Set("qa", "POST", "/v1/messages", roomtest.Reply{Status: 201, Body: `{"message":{"id":"msg_00000000000000000000000000"},"idempotency_replayed":false}`})
	wire.Set("qa", "POST", "/v1/messages/msg_00000000000000000000000000/question-batch:submit", roomtest.Reply{Status: 200,
		Body: `{"message_id":"msg_00000000000000000000000000","state":"answered","sequence":12,"reply_status":"sent","reply_message_id":"msg_00000000000000000000000001"}`})
	wire.Set("qa", "POST", "/v1/messages/msg_00000000000000000000000000/question-batch:withdraw", roomtest.Reply{Status: 200,
		Body: `{"message_id":"msg_00000000000000000000000000","state":"withdrawn","sequence":13}`})
	wire.Set("qa", "GET", "/v1/members/"+holdQAMember+"/question-batches", roomtest.Reply{Status: 200, Body: `{"items":[],"next_after_sequence":0,"has_more":false,"total":0}`})
	wire.Set("qa", "GET", "/v1/snapshot", roomtest.Reply{Status: 200, Body: `{"members":[],"channels":[],"through_sequence":1}`})
	wire.Set("qa", "DELETE", "/v1/session", roomtest.Reply{Status: 204})
	wire.Set("qa", "PUT", "/v1/session/agent-status", roomtest.Reply{Status: 200, Body: `{}`})
	server := roomtest.NewWireServer(t, wire, "qa")
	seedHoldPolicyWire(wire, "qa", server.ProjectID, "hold-qa", holdQAMember)
	room, err := localroom.NewWithSetup(context.Background(), connectorchat.Passive(context.Background()), localroom.Options{ProjectRoot: server.ProjectRoot,
		ExpectedRoomID: server.ProjectID, Subject: "123e4567-e89b-12d3-a456-426614174000",
		Profile: connectorchat.Profile{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture", DisplayPrefix: "Fixture", Description: "Hold test"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = room.Close(context.Background()) })
	saved := holdProjectSettings
	t.Cleanup(func() { holdProjectSettings = saved })
	holdProjectSettings = func(context.Context) (settings.Settings, error) { return settings.Defaults(), nil }

	plain := `{"idempotency_key":"plain","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_00000000000000000000000005"],"text":"hi"}`
	asking := `{"idempotency_key":"asking","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_00000000000000000000000005"],"text":"hi",` +
		`"question_batch":{"answerer_member_id":"mem_00000000000000000000000005","questions":[{"id":"q1","prompt":"Which?","choices":[{"id":"a","label":"A","recommended":true}]}]}}`
	for id, call := range []struct{ method, input string }{
		{"send", plain},
		{"send", asking},
		{connectorchat.ToolQuestionBatchSubmit, `{"message_id":"msg_00000000000000000000000000","answers":[{"question_id":"q1","choice_ids":["a"]}],"idempotency_key":"answer"}`},
		{connectorchat.ToolQuestionBatchWithdraw, `{"message_id":"msg_00000000000000000000000000","idempotency_key":"withdraw"}`},
		{connectorchat.ToolQuestionBatches, `{}`},
	} {
		if _, err := executeManagedTool(context.Background(), room, uint64(id+1), call.method, []byte(call.input), nil); err != nil {
			t.Fatalf("%s %s: %v", call.method, call.input, err)
		}
	}
	var sends []string
	paths := map[string]bool{}
	for _, request := range wire.Requests() {
		paths[request.Method+" "+request.Path] = true
		if request.Method == "POST" && request.Path == "/v1/messages" {
			sends = append(sends, request.Body)
		}
	}
	if len(sends) != 2 || strings.Contains(sends[0], "question_batch") || !strings.Contains(sends[1], `"question_batch":{"answerer_member_id":"mem_00000000000000000000000005"`) {
		t.Fatalf("send bodies = %q", sends)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(sends[1]), &body); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"POST /v1/messages/msg_00000000000000000000000000/question-batch:submit",
		"POST /v1/messages/msg_00000000000000000000000000/question-batch:withdraw",
		"GET /v1/members/" + holdQAMember + "/question-batches",
	} {
		if !paths[path] {
			t.Fatalf("missing %s in %v", path, paths)
		}
	}
}

// The BYOC hold accepts the same send field and Q&A tools.
func TestBYOCHoldForwardsQuestionBatchSendAndTools(t *testing.T) {
	owner, fixture := newHoldFixture(t, true, true)
	var room *holdFakeRoom
	fixture.next = func() *holdFakeRoom {
		room = newHoldFakeRoom()
		return room
	}
	saved := holdProjectSettings
	t.Cleanup(func() { holdProjectSettings = saved })
	holdProjectSettings = func(context.Context) (settings.Settings, error) { return settings.Defaults(), nil }
	plain := `{"idempotency_key":"plain","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_0000000000000000000000000d"],"text":"hi"}`
	asking := `{"idempotency_key":"asking","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_0000000000000000000000000d"],"text":"hi",` +
		`"question_batch":{"answerer_member_id":"mem_0000000000000000000000000d","questions":[{"id":"q1","prompt":"Which?"}]}}`
	for id, call := range []struct{ method, input string }{
		{"send", plain},
		{"send", asking},
		{connectorchat.ToolQuestionBatchSubmit, `{"message_id":"msg_00000000000000000000000000","answers":[{"question_id":"q1","text":"x"}],"idempotency_key":"answer"}`},
		{connectorchat.ToolQuestionBatchWithdraw, `{"message_id":"msg_00000000000000000000000000","idempotency_key":"withdraw"}`},
		{connectorchat.ToolQuestionBatches, `{"state":"answered"}`},
	} {
		// The stream routes exactly as serveManaged does: rendered tools,
		// now including the Q&A tools, to mailboxTool.
		route := owner.toolResult
		if connectorchat.RenderedToolMethod(call.method) {
			route = owner.mailboxTool
		}
		if _, err := route(context.Background(), uint64(id+1), call.method, json.RawMessage(call.input), nil); err != nil {
			t.Fatalf("%s: %v", call.method, err)
		}
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if len(room.sends) != 2 || room.sends[0].QuestionBatch != nil || room.sends[1].QuestionBatch == nil ||
		room.sends[1].QuestionBatch.Questions[0].Prompt != "Which?" {
		t.Fatalf("sends = %+v", room.sends)
	}
	if strings.Join(room.questions, ",") != "submit msg_00000000000000000000000000,withdraw msg_00000000000000000000000000,queue" {
		t.Fatalf("Q&A calls = %v", room.questions)
	}
}
