package copilotbridge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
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

// mentionInputs mirrors the shared list: an explicit JSON null is refused,
// not forwarded as absent.
type mentionInputs []mentionInput

func (inputs *mentionInputs) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errors.New("mentions must be an array; omit it for none")
	}
	var list []mentionInput
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	*inputs = list
	return nil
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

// sendToolSchema mirrors the connector's SendToolSchema: the inferred send
// schema with a mention occurrence's minimum of 1.
func sendToolSchema[T any]() *jsonschema.Schema {
	schema, err := jsonschema.For[T](nil)
	if err != nil {
		panic(fmt.Sprintf("infer the send input schema: %v", err)) // fixed Go types
	}
	if mentions := schema.Properties["mentions"]; mentions != nil && mentions.Items != nil {
		if occurrence := mentions.Items.Properties["occurrence"]; occurrence != nil {
			one := 1.0
			occurrence.Minimum = &one
		}
	}
	if priority := schema.Properties["priority"]; priority != nil {
		priority.Enum = []any{"urgent", "normal", "low"}
	}
	return schema
}
