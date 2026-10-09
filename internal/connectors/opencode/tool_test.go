package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

const testSessionID = "ses_0123456789abcdefghijklmnop"

type fakeRoom struct {
	attachment connectorchat.Attachment
	sent       *connectorchat.SendRequest
	closed     int
}

func (room *fakeRoom) Attachment() connectorchat.Attachment { return room.attachment }
func (room *fakeRoom) AcknowledgeInitialInstructions() connectorchat.Attachment {
	return room.attachment
}
func (*fakeRoom) Connected() bool { return true }
func (*fakeRoom) Snapshot(context.Context) (map[string]any, error) {
	return map[string]any{"through_sequence": json.Number("0")}, nil
}
func (*fakeRoom) History(context.Context, connectorchat.HistoryRequest, bool) (map[string]any, error) {
	return map[string]any{"messages": []any{}}, nil
}
func (room *fakeRoom) Send(_ context.Context, input connectorchat.SendRequest) (map[string]any, error) {
	room.sent = &input
	return map[string]any{"message_id": "msg_test"}, nil
}
func (*fakeRoom) Acknowledge(context.Context, int64) (map[string]any, error) {
	return map[string]any{"through_sequence": json.Number("1")}, nil
}
func (*fakeRoom) TakeInstructionUpdates() []connectorchat.Instruction { return nil }
func (room *fakeRoom) Close(context.Context) error {
	room.closed++
	return nil
}

func TestReadInstructionsKeepsAuthorityEpoch(t *testing.T) {
	r := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_00000000000000000000000004", AuthorityEpoch: 7}}
	value, err := connectorchat.ExecuteTool(context.Background(), r, "read_instructions", []byte(`{}`))
	if err != nil || value["authority_epoch"] != int64(7) {
		t.Fatalf("instructions=%+v err=%v", value, err)
	}
}

func TestRunToolUsesExactSessionAndClosesRoom(t *testing.T) {
	callRoom := &fakeRoom{attachment: connectorchat.Attachment{
		MemberID: "mem_00000000000000000000000004", NativeSubject: testSessionID, ChannelIDs: []string{"chn_global"},
		Instructions: []connectorchat.Instruction{{ChannelID: "chn_global", Text: "coordinate", Revision: 1}},
	}}
	var factorySubject string
	var output bytes.Buffer
	err := runTool(context.Background(), bytes.NewBufferString(`{}`), &output, testSessionID, "status", func(_ context.Context, subject string) (room, error) {
		factorySubject = subject
		return callRoom, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if factorySubject != testSessionID || callRoom.closed != 1 {
		t.Fatalf("subject=%q closed=%d", factorySubject, callRoom.closed)
	}
	var result map[string]any
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["member_id"] != "mem_00000000000000000000000004" || result["native_subject"] != testSessionID || result["attached"] != true {
		t.Fatalf("status = %#v", result)
	}
}

func TestRunToolValidatesIdentityMethodAndInputBeforeRoom(t *testing.T) {
	calls := 0
	factory := func(context.Context, string) (room, error) {
		calls++
		return nil, errors.New("unexpected")
	}
	for _, test := range []struct {
		name, subject, method, input string
	}{
		{"identity", "not-a-session", "status", `{}`},
		{"method", testSessionID, "native_prompt", `{}`},
		{"json", testSessionID, "status", `{"unknown":true}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls = 0
			err := runTool(context.Background(), bytes.NewBufferString(test.input), &bytes.Buffer{}, test.subject, test.method, factory)
			if err == nil {
				t.Fatal("invalid call succeeded")
			}
			if calls != 0 {
				t.Fatalf("factory called %d times", calls)
			}
		})
	}
}

func TestRunToolForwardsOptionalReplyTarget(t *testing.T) {
	for _, target := range []string{"", "msg_parent"} {
		t.Run("target="+target, func(t *testing.T) {
			callRoom := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_00000000000000000000000004", NativeSubject: testSessionID}}
			input := `{"idempotency_key":"idem-1","channel_id":"chn_global","recipient_member_ids":["mem_owner"],"text":"hello"}`
			if target != "" {
				input = `{"idempotency_key":"idem-1","reply_to_message_id":"msg_parent","channel_id":"chn_global","recipient_member_ids":["mem_owner"],"text":"hello"}`
			}
			err := runTool(context.Background(), bytes.NewBufferString(input), &bytes.Buffer{}, testSessionID, "send", func(context.Context, string) (room, error) {
				return callRoom, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if callRoom.sent == nil || callRoom.sent.Text != "hello" || callRoom.sent.ReplyToMessageID != target {
				t.Fatalf("sent = %#v", callRoom.sent)
			}
		})
	}
}
