package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
)

const testSessionID = "ses_0123456789abcdefghijklmnop"

type fakeRoom struct {
	attachment   connectorchat.Attachment
	sent         *connectorchat.SendRequest
	closed       int
	ensured      int
	acknowledged []string
	consumed     []connectorchat.Instruction
	policyError  error
	questions    []string
}

func (room *fakeRoom) Attachment() connectorchat.Attachment { return room.attachment }
func (*fakeRoom) MarkSeen(context.Context, []string) (connectorchat.MailboxSeen, error) {
	return connectorchat.MailboxSeen{}, nil
}
func (room *fakeRoom) AcknowledgeInitialInstructions() connectorchat.Attachment {
	return room.attachment
}

// An uninitialized room has a valid revision-zero policy but no pending body.
func (*fakeRoom) ReadRoomInstructions(context.Context) (*connectorchat.PresentedRoomInstructions, error) {
	return &connectorchat.PresentedRoomInstructions{Instructions: connectorchat.RoomInstructions{RoomID: "prj_00000000000000000000000000"}, SessionGeneration: 1}, nil
}
func (*fakeRoom) PendingRoomInstructions() *connectorchat.PresentedRoomInstructions { return nil }
func (*fakeRoom) ConsumePresentedRoomInstructions(*connectorchat.PresentedRoomInstructions) bool {
	return false
}

func (*fakeRoom) Connected() bool { return true }
func (room *fakeRoom) Snapshot(context.Context) (map[string]any, error) {
	return map[string]any{"through_sequence": json.Number("0"), "room_instructions": connectorchat.RoomInstructions{RoomID: "prj_00000000000000000000000000"}, "instructions": room.attachment.Instructions,
		"cohorts": []any{map[string]any{"channel_id": "chn_00000000000000000000000004", "member_ids": []string{room.attachment.MemberID}}}}, nil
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
func (room *fakeRoom) EnsureConnected(context.Context) error          { room.ensured++; return nil }
func (room *fakeRoom) PresentationSettings(context.Context) (settings.Settings, error) {
	return settings.Defaults(), room.policyError
}
func (room *fakeRoom) PendingInstructionUpdates() []connectorchat.Instruction {
	return room.attachment.Instructions
}
func (room *fakeRoom) ConsumePresentedInstructions(updates []connectorchat.Instruction) int {
	room.consumed = append(room.consumed, updates...)
	return len(updates)
}
func (*fakeRoom) Instruction(context.Context, string) (*connectorchat.Instruction, error) {
	return nil, nil
}
func (*fakeRoom) Mailbox(context.Context, connectorchat.MailboxRequest) (connectorchat.MailboxPage, error) {
	return connectorchat.MailboxPage{}, nil
}
func (*fakeRoom) Message(context.Context, string) (map[string]any, error) {
	return nil, errors.New("not found")
}
func (*fakeRoom) Notice(context.Context, string) (map[string]any, error) {
	return nil, errors.New("not found")
}
func (room *fakeRoom) AcknowledgeEntries(_ context.Context, ids []string) (connectorchat.MailboxAcknowledgment, error) {
	room.acknowledged = append(room.acknowledged, ids...)
	return connectorchat.MailboxAcknowledgment{Items: []connectorchat.MailboxAcknowledgedItem{}}, nil
}
func (room *fakeRoom) Close(context.Context) error {
	room.closed++
	return nil
}

func TestRunToolUsesExactSessionAndClosesRoom(t *testing.T) {
	callRoom := &fakeRoom{attachment: connectorchat.Attachment{
		MemberID: "mem_00000000000000000000000004", AuthorityEpoch: 7, NativeSubject: testSessionID, ChannelIDs: []string{"chn_00000000000000000000000004"},
		Instructions: []connectorchat.Instruction{{ChannelID: "chn_00000000000000000000000004", Text: "coordinate", Revision: 1}},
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
	var text string
	if err := json.Unmarshal(output.Bytes(), &text); err != nil {
		t.Fatal(err)
	}
	line, _, _ := strings.Cut(text, "\n")
	var result map[string]any
	if err := json.Unmarshal([]byte(line), &result); err != nil {
		t.Fatal(err)
	}
	if result["member_id"] != "mem_00000000000000000000000004" || result["native_subject"] != testSessionID || result["attached"] != true || result["authority_epoch"] != float64(7) || result["instructions"] != nil || result["channel_ids"] != nil {
		t.Fatalf("status = %s", text)
	}
	if !strings.Contains(text, "coordinate") || len(callRoom.consumed) != 1 {
		t.Fatalf("instructions were not selectively presented: %s consumed=%v", text, callRoom.consumed)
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
		{"cursor ack", testSessionID, "acknowledge", `{"through_sequence":1}`},
		{"backward inbox", testSessionID, "inbox", `{"at_or_before_sequence":1}`},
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

func TestRunToolAcknowledgesExplicitIDsAfterForegroundAcquisition(t *testing.T) {
	callRoom := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_00000000000000000000000004"}}
	err := runTool(context.Background(), strings.NewReader(`{"ids":["msg_00000000000000000000000004"]}`), &bytes.Buffer{}, testSessionID, "acknowledge",
		func(context.Context, string) (room, error) { return callRoom, nil })
	if err != nil || callRoom.ensured != 1 || len(callRoom.acknowledged) != 1 || callRoom.acknowledged[0] != "msg_00000000000000000000000004" || callRoom.closed != 1 {
		t.Fatalf("ack err=%v ensure=%d ids=%v close=%d", err, callRoom.ensured, callRoom.acknowledged, callRoom.closed)
	}
}

func TestRunToolPolicyFailurePrecedesSendAndCloses(t *testing.T) {
	callRoom := &fakeRoom{policyError: errors.New("policy unavailable")}
	err := runTool(context.Background(), strings.NewReader(`{"idempotency_key":"k","channel_id":"chn_global","recipient_member_ids":["mem_owner"],"text":"hello"}`), &bytes.Buffer{}, testSessionID, "send",
		func(context.Context, string) (room, error) { return callRoom, nil })
	if !errors.Is(err, callRoom.policyError) || callRoom.sent != nil || callRoom.closed != 1 {
		t.Fatalf("err=%v sent=%v closed=%d", err, callRoom.sent, callRoom.closed)
	}
}

type failedToolOutput struct{ err error }

func (writer failedToolOutput) Write([]byte) (int, error) { return 0, writer.err }

func TestRunToolFailedOutputDoesNotConsumeInstructions(t *testing.T) {
	callRoom := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_00000000000000000000000004",
		Instructions: []connectorchat.Instruction{{ChannelID: "chn_00000000000000000000000004", Revision: 1, Text: "keep pending"}}}}
	failure := errors.New("lost tool output")
	err := runTool(context.Background(), strings.NewReader(`{}`), failedToolOutput{failure}, testSessionID, "status",
		func(context.Context, string) (room, error) { return callRoom, nil })
	if !errors.Is(err, failure) || len(callRoom.consumed) != 0 || callRoom.closed != 1 {
		t.Fatalf("err=%v consumed=%v closed=%d", err, callRoom.consumed, callRoom.closed)
	}
}

func (room *fakeRoom) React(context.Context, bool, string, string, string) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (room *fakeRoom) Reactions(context.Context, string, string, string, int) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (room *fakeRoom) SubmitQuestionBatch(_ context.Context, messageID string, _ []connectorchat.QuestionAnswerInput, _ string) (map[string]any, error) {
	room.questions = append(room.questions, "submit")
	return map[string]any{"message_id": messageID, "state": "answered", "sequence": 9, "reply_status": "sent", "reply_message_id": "msg_reply"}, nil
}

func (room *fakeRoom) WithdrawQuestionBatch(_ context.Context, messageID, _ string) (map[string]any, error) {
	room.questions = append(room.questions, "withdraw")
	return map[string]any{"message_id": messageID, "state": "withdrawn", "sequence": 9}, nil
}

func (room *fakeRoom) QuestionBatches(context.Context, connectorchat.QuestionBatchesRequest) (map[string]any, error) {
	room.questions = append(room.questions, "queue")
	return map[string]any{"items": []any{}, "next_after_sequence": 0, "has_more": false, "total": 0}, nil
}

func (room *fakeRoom) ReportWholeMessages(ctx context.Context, items []connectorchat.ReadAheadItem) error {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	_, err := room.MarkSeen(ctx, ids)
	return err
}

func (r *fakeRoom) OwnMember() connectorchat.Member {
	return connectorchat.Member{ID: r.attachment.MemberID, Membership: "active"}
}
