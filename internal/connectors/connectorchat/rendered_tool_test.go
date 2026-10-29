package connectorchat

import (
	"context"
	"errors"
	"testing"
)

// Every rendered method has a validator and an executor; anything else fails
// closed in both.
func TestRenderedToolDispatchCoversEveryClassifiedMethod(t *testing.T) {
	for _, method := range []string{"inbox", "message", "acknowledge", "history", "room_snapshot", "read_instructions", ToolWorkerConversation} {
		if !RenderedToolMethod(method) {
			t.Fatalf("%s is not classified as rendered", method)
		}
		if err := ValidateRenderedTool(method, []byte(`{}`)); errors.Is(err, ErrUnsupportedToolMethod) {
			t.Fatalf("%s has no validator", method)
		}
		if _, err := ExecuteRenderedTool(context.Background(), failingRenderedRoom{}, method, []byte(`{}`), MailboxPresentation{}); errors.Is(err, ErrUnsupportedToolMethod) {
			t.Fatalf("%s has no executor", method)
		}
	}
	for _, method := range []string{"send", "status", "leave", "join", ""} {
		if RenderedToolMethod(method) || !errors.Is(ValidateRenderedTool(method, []byte(`{}`)), ErrUnsupportedToolMethod) {
			t.Fatalf("%s is treated as rendered", method)
		}
	}
}

var errFakeRoom = errors.New("fake room")

// failingRenderedRoom fails every read, so dispatch is observable without I/O.
type failingRenderedRoom struct{}

func (failingRenderedRoom) MarkSeen(context.Context, []string) (MailboxSeen, error) {
	return MailboxSeen{}, errFakeRoom
}

func (failingRenderedRoom) Mailbox(context.Context, MailboxRequest) (MailboxPage, error) {
	return MailboxPage{}, errFakeRoom
}
func (failingRenderedRoom) Message(context.Context, string) (map[string]any, error) {
	return nil, errFakeRoom
}
func (failingRenderedRoom) Notice(context.Context, string) (map[string]any, error) {
	return nil, errFakeRoom
}
func (failingRenderedRoom) AcknowledgeEntries(context.Context, []string) (MailboxAcknowledgment, error) {
	return MailboxAcknowledgment{}, errFakeRoom
}
func (failingRenderedRoom) History(context.Context, HistoryRequest, bool) (map[string]any, error) {
	return nil, errFakeRoom
}
func (failingRenderedRoom) Snapshot(context.Context) (map[string]any, error) { return nil, errFakeRoom }
func (failingRenderedRoom) Instruction(context.Context, string) (*Instruction, error) {
	return nil, errFakeRoom
}

func (room failingRenderedRoom) React(context.Context, bool, string, string, string) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (room failingRenderedRoom) Reactions(context.Context, string, string, string, int) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (room failingRenderedRoom) SubmitQuestionBatch(context.Context, string, []QuestionAnswerInput, string) (map[string]any, error) {
	return nil, nil
}

func (room failingRenderedRoom) WithdrawQuestionBatch(context.Context, string, string) (map[string]any, error) {
	return nil, nil
}

func (room failingRenderedRoom) QuestionBatches(context.Context, QuestionBatchesRequest) (map[string]any, error) {
	return nil, nil
}

func (r failingRenderedRoom) ReportWholeMessages(ctx context.Context, items []ReadAheadItem) error {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	_, err := r.MarkSeen(ctx, ids)
	return err
}
