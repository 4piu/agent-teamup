package connectorchat

import (
	"context"
	"errors"
)

// RenderedToolRoom is everything the rendered model-facing reads and the
// acknowledge mutation need from a room.
type RenderedToolRoom interface {
	MailboxSeenReporter
	MailboxEntryRoom
	MailboxHistoryRoom
	MailboxInstructionsRoom
	MailboxReactionsRoom
	MailboxQuestionBatchRoom
}

// RenderedToolMethod reports the tools whose results are rendered text.
func RenderedToolMethod(method string) bool {
	switch method {
	case "inbox", "message", "acknowledge", "history", "room_snapshot", "read_instructions", ToolWorkerConversation:
		return true
	}
	return ReactionTool(method) || QuestionBatchTool(method)
}

// ValidateRenderedTool checks a rendered tool's input before any acquisition.
func ValidateRenderedTool(method string, raw []byte) error {
	switch method {
	case "history":
		return ValidateMailboxHistoryTool(raw)
	case "room_snapshot":
		return ValidateMailboxSnapshotTool(raw)
	case "read_instructions":
		return ValidateMailboxInstructionsTool(raw)
	case "inbox", "message", "acknowledge":
		return ValidateMailboxEntryTool(method, raw)
	case ToolReactAdd, ToolReactRemove, ToolReactions:
		return ValidateReactionTool(method, raw)
	case ToolQuestionBatchSubmit, ToolQuestionBatchWithdraw, ToolQuestionBatches:
		return ValidateQuestionBatchTool(method, raw)
	case ToolWorkerConversation:
		_, err := EncodeRoomAdmin(method, raw)
		return err
	}
	return ErrUnsupportedToolMethod
}

// ExecuteRenderedTool runs one rendered tool through its shared executor.
func ExecuteRenderedTool(ctx context.Context, room RenderedToolRoom, method string, raw []byte, p MailboxPresentation) (RenderedMailbox, error) {
	if room == nil {
		return RenderedMailbox{}, errors.New("valid Teamup room is required")
	}
	if _, ok := room.(interface{ OperationSettingsBound() }); ok {
		var served *OperationSettings
		ctx, served = WithOperationSettings(ctx)
		p.ResolveSettings = served.Settings
	}
	switch method {
	case "history":
		return ExecuteMailboxHistoryTool(ctx, room, raw, p)
	case "room_snapshot":
		return ExecuteMailboxSnapshotTool(ctx, room, raw, p)
	case "read_instructions":
		return ExecuteMailboxInstructionsTool(ctx, room, raw, p)
	case "inbox", "message", "acknowledge":
		return ExecuteMailboxEntryTool(ctx, room, method, raw, p)
	case ToolReactAdd, ToolReactRemove, ToolReactions:
		return ExecuteReactionTool(ctx, room, method, raw, p)
	case ToolQuestionBatchSubmit, ToolQuestionBatchWithdraw, ToolQuestionBatches:
		return ExecuteQuestionBatchTool(ctx, room, method, raw, p)
	case ToolWorkerConversation:
		admin, ok := room.(RoomAdminRoom)
		if !ok {
			return RenderedMailbox{}, errors.New("Teamup room does not provide managed-worker reads")
		}
		return ExecuteWorkerConversationTool(ctx, admin, raw, p)
	}
	return RenderedMailbox{}, ErrUnsupportedToolMethod
}
