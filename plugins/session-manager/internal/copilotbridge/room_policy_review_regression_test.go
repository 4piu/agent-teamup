package copilotbridge

import (
	"encoding/json"
	"testing"
)

func TestReviewRoomSelectorRejectsEmptyCompanionsBeforeTypedForward(t *testing.T) {
	schema := readInstructionsToolSchema()
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{"room":true,"channel_id":""}`, `{"room":true,"revision":null}`, `{"room":true,"after_channel_id":""}`} {
		var input any
		_ = json.Unmarshal([]byte(raw), &input)
		if resolved.Validate(input) == nil {
			var typed readInstructionsInput
			_ = json.Unmarshal([]byte(raw), &typed)
			forwarded, _ := json.Marshal(typed)
			t.Errorf("invalid mixed selector admitted and forwarded as %s (input %s)", forwarded, raw)
		}
	}
}
