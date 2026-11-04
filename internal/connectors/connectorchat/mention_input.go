package connectorchat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/google/jsonschema-go/jsonschema"
)

// MentionInput is one agent mention: an exact literal occurrence of Text in
// the send's text, naming exactly one member or channel. The connector turns
// it into the core's code-point span, so a model never counts offsets.
type MentionInput struct {
	Text       string `json:"text" jsonschema:"the mention exactly as written in text, such as @Hooman or #core"`
	Occurrence int    `json:"occurrence,omitempty" jsonschema:"which literal occurrence of the mention text to annotate, counting from 1 at the start of the message; 1 by default"`
	MemberID   string `json:"member_id,omitempty" jsonschema:"the mentioned member's full mem_ ID; set this or channel_id"`
	ChannelID  string `json:"channel_id,omitempty" jsonschema:"the mentioned channel's full chn_ ID; set this or member_id"`
}

// MentionInputs is send's mentions list. Absent means none; an explicit JSON
// null is refused as the core refuses it, rather than read as absent.
type MentionInputs []MentionInput

func (inputs *MentionInputs) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errors.New("mentions must be an array; omit it for none")
	}
	var list []MentionInput
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	*inputs = list
	return nil
}

// UnmarshalJSON refuses explicit null and unknown fields, as the core does,
// and an occurrence below 1; an absent occurrence means the first.
func (input *MentionInput) UnmarshalJSON(data []byte) error {
	type plain MentionInput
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

// mentionSpan is the core's wire form of one mention.
type mentionSpan struct {
	Start  int    `json:"start"`
	Length int    `json:"length"`
	Kind   string `json:"kind"`
	ID     string `json:"id"`
}

// resolveMentions selects each entry's occurrence of its text in the whole
// message text, counting non-overlapping literal occurrences from the start,
// and returns the spans in text order. Nothing is guessed: missing text or
// overlapping selections refuse the send and name the entry.
func resolveMentions(text string, inputs []MentionInput) ([]mentionSpan, error) {
	runes := []rune(text)
	spans := make([]mentionSpan, 0, len(inputs))
	entries := make([]int, 0, len(inputs))
	for index, input := range inputs {
		entry := index + 1
		span := mentionSpan{Kind: "member", ID: input.MemberID}
		switch {
		case input.MemberID != "" && input.ChannelID != "", input.MemberID == "" && input.ChannelID == "":
			return nil, fmt.Errorf("mention %d: set exactly one of member_id or channel_id", entry)
		case input.ChannelID != "":
			span.Kind, span.ID = "channel", input.ChannelID
		}
		token := []rune(input.Text)
		sigil := '@'
		if span.Kind == "channel" {
			sigil = '#'
		}
		// Checked here, before the spans are sorted, so a refusal names the
		// caller's own entry rather than its sorted position.
		if len(token) < 2 || token[0] != sigil {
			return nil, fmt.Errorf("mention %d: a %s mention's text is %q and at least one more character", entry, span.Kind, sigil)
		}
		if prefix := map[string]string{"member": "mem", "channel": "chn"}[span.Kind]; identity.Validate(span.ID, prefix) != nil {
			return nil, fmt.Errorf("mention %d: %s_id must be a full %s_ ID", entry, span.Kind, prefix)
		}
		occurrence := max(input.Occurrence, 1)
		start, seen := -1, 0
		for at := 0; at+len(token) <= len(runes); {
			if string(runes[at:at+len(token)]) != input.Text {
				at++
				continue
			}
			if seen++; seen == occurrence {
				start = at
				break
			}
			at += len(token)
		}
		if start < 0 {
			return nil, fmt.Errorf("mention %d: %q occurs %d time(s) in text, not %d", entry, input.Text, seen, occurrence)
		}
		span.Start, span.Length = start, len(token)
		spans = append(spans, span)
		entries = append(entries, entry)
	}
	order := make([]int, len(spans))
	for index := range order {
		order[index] = index
	}
	sort.SliceStable(order, func(a, b int) bool { return spans[order[a]].Start < spans[order[b]].Start })
	sorted := make([]mentionSpan, 0, len(spans))
	for position, index := range order {
		if position > 0 {
			previous := order[position-1]
			if spans[previous].Start+spans[previous].Length > spans[index].Start {
				return nil, fmt.Errorf("mentions %d and %d select overlapping text", min(entries[previous], entries[index]), max(entries[previous], entries[index]))
			}
		}
		sorted = append(sorted, spans[index])
	}
	return sorted, nil
}

// MentionSendSchema is the JSON schema of send's mentions for surfaces that
// declare their tool schemas by hand.
func MentionSendSchema() map[string]any {
	text := map[string]any{"type": "string"}
	entry := map[string]any{"type": "object", "additionalProperties": false, "required": []string{"text"},
		"properties": map[string]any{"text": text, "occurrence": map[string]any{"type": "integer", "minimum": 1},
			"member_id": text, "channel_id": text}}
	return map[string]any{"type": "array", "items": entry,
		"description": "Optional mentions: for each @member or #channel you address or refer to in text, the mention's exact text and the member_id or channel_id it names, plus occurrence (counting from 1) when the same text appears more than once."}
}

// SendToolSchema is the inferred MCP input schema of a send input type,
// with the minimum of 1 for a mention's occurrence that a struct tag cannot
// express. Decoding refuses an occurrence below 1 either way.
func SendToolSchema[T any]() *jsonschema.Schema {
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
	if within := schema.Properties["reply_within_ms"]; within != nil {
		one := 1.0
		within.Minimum = &one
	}

	if from := schema.Properties["reply_from_member_ids"]; from != nil {
		one, hundred := 1, 100
		from.Type, from.Types = "array", nil
		from.MinItems, from.MaxItems, from.UniqueItems = &one, &hundred, true
	}
	return schema
}
