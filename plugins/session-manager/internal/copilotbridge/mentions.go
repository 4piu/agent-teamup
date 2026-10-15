package copilotbridge

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// mentionInput mirrors the connector's shared agent mention: an exact
// literal occurrence of text, naming exactly one member or channel. The
// bound hold resolves it to the core's span.
type mentionInput struct {
	Text       string `json:"text" jsonschema:"the mention exactly as written in text, such as @Hooman or #core"`
	Occurrence int    `json:"occurrence,omitempty" jsonschema:"which literal occurrence of the mention text to annotate, counting from 1 at the start of the message; 1 by default"`
	MemberID   string `json:"member_id,omitempty" jsonschema:"the mentioned member's full mem_ ID; set this or channel_id"`
	ChannelID  string `json:"channel_id,omitempty" jsonschema:"the mentioned channel's full chn_ ID; set this or member_id"`
}

// UnmarshalJSON refuses explicit null, unknown fields (raw spans included)
// and an occurrence below 1, as the shared input does.
func (input *mentionInput) UnmarshalJSON(data []byte) error {
	type plain mentionInput
	if err := decodeQuestionObject(data, (*plain)(input)); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(data, &fields)
	if value, present := fields["occurrence"]; present && input.Occurrence < 1 {
		return fmt.Errorf("occurrence must be 1 or more, not %s", bytes.TrimSpace(value))
	}
	return nil
}
