package opencode

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
)

// The OpenCode bridge decodes strictly: it accepts send's question_batch and
// the Q&A tools, still refuses unknown fields, and leaves a plain send as it
// was.
func TestOpenCodeBridgeForwardsQuestionBatchSendAndTools(t *testing.T) {
	room := newPersistentFakeRoom(connectorchat.Attachment{MemberID: "mem_00000000000000000000000004", NativeSubject: testSessionID})
	run := func(tool, payload string) error {
		raw := json.RawMessage(payload)
		if err := validateModelTool(tool, raw); err != nil {
			return err
		}
		_, _, err := executeModelToolWithPolicy(context.Background(), room, tool, raw, nil, settings.Defaults())
		return err
	}
	if err := run("send", `{"idempotency_key":"plain","channel_id":"chn_00000000000000000000000004","recipient_member_ids":["mem_00000000000000000000000005"],"text":"hi"}`); err != nil || room.sent.QuestionBatch != nil {
		t.Fatalf("plain send = %+v, %v", room.sent, err)
	}
	if err := run("send", `{"idempotency_key":"asking","channel_id":"chn_00000000000000000000000004","recipient_member_ids":["mem_00000000000000000000000005"],"text":"hi","question_batch":{"answerer_member_id":"mem_00000000000000000000000005","questions":[{"id":"q1","prompt":"Which?"}]}}`); err != nil ||
		room.sent.QuestionBatch == nil || room.sent.QuestionBatch.Questions[0].ID != "q1" {
		t.Fatalf("send with a batch = %+v, %v", room.sent, err)
	}
	if err := run("send", `{"idempotency_key":"bad","channel_id":"c","recipient_member_ids":["m"],"text":"hi","question_batch":{"answerer_member_id":"m","questions":[{"id":"q","prompt":"p","due":1}]}}`); err == nil {
		t.Fatal("an unknown batch field was accepted")
	}
	for _, call := range []struct{ tool, payload string }{
		{connectorchat.ToolQuestionBatchSubmit, `{"message_id":"msg_00000000000000000000000000","answers":[{"question_id":"q1","text":"x"}],"idempotency_key":"a"}`},
		{connectorchat.ToolQuestionBatchWithdraw, `{"message_id":"msg_00000000000000000000000000","idempotency_key":"w"}`},
		{connectorchat.ToolQuestionBatches, `{}`},
	} {
		if err := run(call.tool, call.payload); err != nil {
			t.Fatalf("%s: %v", call.tool, err)
		}
	}
	if strings.Join(room.questions, ",") != "submit,withdraw,queue" {
		t.Fatalf("Q&A calls = %v", room.questions)
	}
}
