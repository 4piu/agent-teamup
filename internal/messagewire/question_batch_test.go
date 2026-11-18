package messagewire

import (
	"math"
	"testing"
)

func TestTerminalQuestionBatchForMeasure(t *testing.T) {
	batch := TerminalQuestionBatchForMeasure(QuestionBatch{AnswererMemberID: "answerer"}, "source")
	if batch.State != "withdrawn" || batch.Sequence != math.MaxInt64 || batch.ReplyStatus == nil || *batch.ReplyStatus != "sent" || batch.ReplyMessageID == nil || *batch.ReplyMessageID != "source" || batch.ClosedByMemberID == nil || *batch.ClosedByMemberID != "answerer" || batch.ClosedAt == nil || *batch.ClosedAt != "2006-01-02T15:04:05.999999999Z" {
		t.Fatalf("terminal metadata = %+v", batch)
	}
}
