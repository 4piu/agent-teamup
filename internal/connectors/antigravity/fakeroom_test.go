package antigravity

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/settings"
)

var _ = bytes.Equal
var _ = testing.Short

type fakeRoom struct {
	policy        *connectorchat.RoomInstructions
	pendingPolicy *connectorchat.PresentedRoomInstructions
	attachment    connectorchat.Attachment
	connected     bool
	updates       []connectorchat.Instruction

	mu          sync.Mutex
	ensureCalls int
	sendCalls   int
	lastSend    connectorchat.SendRequest
	closed      int
	statuses    []localroom.AgentStatus

	mailbox      connectorchat.MailboxPage
	acknowledged []string
	seen         []string

	adminCalls    []connectorchat.RoomAdminCall
	adminResponse map[string]any
	adminErr      error
}

func (room *fakeRoom) CurrentRoomInstructions() *connectorchat.RoomInstructions { return room.policy }
func (*fakeRoom) PresentationSettings(context.Context) (settings.Settings, error) {
	return settings.Defaults(), nil
}
func (*fakeRoom) CommitReadySettings(context.Context) (settings.Settings, error) {
	return settings.Defaults(), nil
}
func (room *fakeRoom) PendingRoomInstructions() *connectorchat.PresentedRoomInstructions {
	return room.pendingPolicy.Clone()
}
func (room *fakeRoom) ConsumePresentedRoomInstructions(shown *connectorchat.PresentedRoomInstructions) bool {
	if shown != nil && room.pendingPolicy != nil && shown.SessionGeneration == room.pendingPolicy.SessionGeneration && shown.Instructions.Equal(room.pendingPolicy.Instructions) {
		room.pendingPolicy = nil
		return true
	}
	return false
}
func (room *fakeRoom) ReadRoomInstructions(context.Context) (*connectorchat.PresentedRoomInstructions, error) {
	if room.policy == nil {
		return nil, errors.New("no policy")
	}
	return &connectorchat.PresentedRoomInstructions{Instructions: room.policy.Clone()}, nil
}

func (room *fakeRoom) RoomAdmin(_ context.Context, call connectorchat.RoomAdminCall) (connectorchat.RoomAdminResponse, error) {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.adminCalls = append(room.adminCalls, call)
	return connectorchat.RoomAdminResponse{Status: 201, Body: room.adminResponse}, room.adminErr
}

func (room *fakeRoom) MarkSeen(ctx context.Context, ids []string) (connectorchat.MailboxSeen, error) {
	room.mu.Lock()
	defer room.mu.Unlock()
	if !connectorchat.IsPassive(ctx) {
		return connectorchat.MailboxSeen{}, errors.New("seen is not passive")
	}
	room.seen = append(room.seen, ids...)
	return connectorchat.MailboxSeen{}, nil
}

// fakeMemberID is a valid member ID for snapshot projections; the
// fake attachments use readable IDs that the projection would reject.
var fakeMemberID, _ = identity.Generate("mem")

func (room *fakeRoom) Attachment() connectorchat.Attachment { return room.attachment }

func (room *fakeRoom) EnsureConnected(context.Context) error {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.ensureCalls++
	return nil
}

func (room *fakeRoom) Connected() bool { return room.connected }

func (room *fakeRoom) Snapshot(context.Context) (map[string]any, error) {
	room.mu.Lock()
	defer room.mu.Unlock()
	status := "idle"
	if len(room.statuses) > 0 {
		status = room.statuses[len(room.statuses)-1].Status
	}
	return map[string]any{"through_sequence": 1, "members": []any{map[string]any{"id": fakeMemberID, "status": status, "mail_paused": false}}}, nil
}

func (room *fakeRoom) History(context.Context, connectorchat.HistoryRequest, bool) (map[string]any, error) {
	return map[string]any{}, nil
}

func (room *fakeRoom) Send(_ context.Context, request connectorchat.SendRequest) (map[string]any, error) {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.sendCalls++
	room.lastSend = request
	return map[string]any{}, nil
}

func (room *fakeRoom) Mailbox(context.Context, connectorchat.MailboxRequest) (connectorchat.MailboxPage, error) {
	room.mu.Lock()
	defer room.mu.Unlock()
	return room.mailbox, nil
}

func (room *fakeRoom) Message(context.Context, string) (map[string]any, error) {
	return nil, errors.New("fake room has no messages")
}

func (room *fakeRoom) Instruction(context.Context, string) (*connectorchat.Instruction, error) {
	return nil, nil
}

func (room *fakeRoom) PendingInstructionUpdates() []connectorchat.Instruction {
	room.mu.Lock()
	defer room.mu.Unlock()
	return append([]connectorchat.Instruction(nil), room.updates...)
}

func (room *fakeRoom) ConsumePresentedInstructions(shown []connectorchat.Instruction) int {
	room.mu.Lock()
	defer room.mu.Unlock()
	kept, consumed := room.updates[:0], 0
	for _, update := range room.updates {
		presented := false
		for _, value := range shown {
			presented = presented || value.ChannelID == update.ChannelID && value.Removed == update.Removed && value.Revision >= update.Revision
		}
		if presented {
			consumed++
		} else {
			kept = append(kept, update)
		}
	}
	room.updates = kept
	return consumed
}

func (room *fakeRoom) TakeInstructionUpdates() []connectorchat.Instruction {
	room.mu.Lock()
	defer room.mu.Unlock()
	updates := append([]connectorchat.Instruction(nil), room.updates...)
	room.updates = nil
	return updates
}

func (room *fakeRoom) Close(context.Context) error {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.closed++
	return nil
}

func (room *fakeRoom) UpdateStatus(_ context.Context, status localroom.AgentStatus) error {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.statuses = append(room.statuses, status)
	return nil
}

func (room *fakeRoom) React(context.Context, bool, string, string, string) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (room *fakeRoom) Reactions(context.Context, string, string, string, int) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (room *fakeRoom) SubmitQuestionBatch(_ context.Context, messageID string, _ []connectorchat.QuestionAnswerInput, _ string) (map[string]any, error) {
	return map[string]any{"message_id": messageID, "state": "answered", "sequence": 9, "reply_status": "sent", "reply_message_id": "msg_reply"}, nil
}

func (room *fakeRoom) WithdrawQuestionBatch(_ context.Context, messageID, _ string) (map[string]any, error) {
	return map[string]any{"message_id": messageID, "state": "withdrawn", "sequence": 9}, nil
}

func (room *fakeRoom) QuestionBatches(context.Context, connectorchat.QuestionBatchesRequest) (map[string]any, error) {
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

func (room *fakeRoom) OwnMember() connectorchat.Member {
	return connectorchat.Member{ID: room.attachment.MemberID, Membership: "active"}
}
