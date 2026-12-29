// Package messagewire is the shared message document and admission-size
// contract. It depends on neither the repository nor a connector SDK.
package messagewire

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
)

type Content struct {
	Format string `json:"format"`
	Text   string `json:"text"`
}

type Source struct {
	Kind             string `json:"kind"`
	ServiceID        string `json:"service_id"`
	PluginID         string `json:"plugin_id"`
	ExternalSystem   string `json:"external_system"`
	ExternalActorRef string `json:"external_actor_ref"`
}

// Attachment describes one file attached to a message. Removed attachments
// keep their metadata; only the file is gone.
type Attachment struct {
	ID        string `json:"id"`
	FileName  string `json:"file_name"`
	MediaType string `json:"media_type"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	Removed   bool   `json:"removed"`
}

// Attachment name and media-type bounds. A file name is at most NAME_MAX (255
// bytes) so it survives a download; a media type is at most 255 bytes of
// RFC 6838 restricted-name characters.
const (
	MaxAttachmentFileNameBytes  = 255
	MaxAttachmentMediaTypeBytes = 255
)

type ReadState struct {
	OwesReply  bool    `json:"owes_reply"`
	MemberID   string  `json:"member_id"`
	SeenAt     *string `json:"seen_at"`
	RepliedAt  *string `json:"replied_at"`
	ReplyState *string `json:"reply_state"`
}

type Message struct {
	RegardingMessageID *string         `json:"regarding_message_id"`
	ID                 string          `json:"id"`
	AcceptedSequence   int64           `json:"accepted_sequence"`
	SenderMemberID     string          `json:"sender_member_id"`
	SenderLabel        string          `json:"sender_label,omitempty"`
	ChannelID          string          `json:"channel_id"`
	RecipientMemberIDs []string        `json:"recipient_member_ids"`
	Content            Content         `json:"content"`
	Priority           string          `json:"priority"`
	Complete           *bool           `json:"complete,omitempty"`
	ReplyToMessageID   *string         `json:"reply_to_message_id"`
	ReplyBy            *string         `json:"reply_by"`
	SelectorProvenance json.RawMessage `json:"selector_provenance"`
	CreatedAt          string          `json:"created_at"`
	Source             *Source         `json:"source"`
	ReadState          []ReadState     `json:"read_state"`
	// Attachments are the message's files in send order; empty when none.
	Attachments []Attachment `json:"attachments"`
	// Reactions is always present; a missing field means an older server.
	Reactions Reactions `json:"reactions"`
	// QuestionBatch is the message's Q&A batch, or null when it has none.
	QuestionBatch *QuestionBatch `json:"question_batch"`
	// QuestionBatchAnswer is the batch answered by this generated reply, or null.
	QuestionBatchAnswer *QuestionBatchAnswer `json:"question_batch_answer"`
	// Mentions annotate spans of the text with the member or channel they
	// name, each with its current name; empty when there are none.
	Mentions []Mention `json:"mentions"`
	// SearchExcerpt is present only in search results.
	SearchExcerpt *SearchExcerpt `json:"search_excerpt,omitempty"`
	// SearchFiles is present exactly when SearchExcerpt is: the files whose
	// name holds a matched term, in send order (empty when only the text
	// matched).
	SearchFiles *[]SearchFile `json:"search_files,omitempty"`
}

// SearchFile is one file of a search result whose name matched. Ranges are
// sorted, non-overlapping, half-open [start, end) positions in Unicode code
// points within the file's name.
type SearchFile struct {
	AttachmentID string   `json:"attachment_id"`
	Ranges       [][2]int `json:"ranges"`
}

// Reactions is the first page of a message's emoji summaries, in emoji
// order. MoreEmoji counts the rest; NextCursor continues to them and is null
// when none remain. A client keeps the copy with the higher Sequence: equal
// sequences mean equal reaction state, apart from ReactedByCaller, which
// belongs to the reader and must not be shared across readers.
type Reactions struct {
	Sequence   int64             `json:"sequence"`
	Items      []ReactionSummary `json:"items"`
	MoreEmoji  int64             `json:"more_emoji"`
	NextCursor *string           `json:"next_cursor"`
}

// MarshalJSON writes nil Items as an empty array, so the zero value is the
// empty reactions object that every new message carries.
func (value Reactions) MarshalJSON() ([]byte, error) {
	type plain Reactions
	if value.Items == nil {
		value.Items = []ReactionSummary{}
	}
	return json.Marshal(plain(value))
}

// ReactionSummary is one emoji on a message: its count, whether the reader
// reacted with it, and its first reactors in reactor order.
type ReactionSummary struct {
	Emoji           string   `json:"emoji"`
	Count           int64    `json:"count"`
	ReactedByCaller bool     `json:"reacted_by_caller"`
	MemberIDs       []string `json:"member_ids"`
	MoreMembers     int64    `json:"more_members"`
}

// QuestionBatch is a message's immutable questions for one answerer and
// their state (open, answered, withdrawn or dismissed). Every field is present: answers, reply_status and
// reply_message_id are null unless answered; closed_by_member_id and
// closed_at are null while open. Sequence is the event sequence of the
// batch's last change; a client keeps the copy with the higher one.
type QuestionBatch struct {
	AnswererMemberID string           `json:"answerer_member_id"`
	State            string           `json:"state"`
	Sequence         int64            `json:"sequence"`
	Questions        []Question       `json:"questions"`
	Answers          []QuestionAnswer `json:"answers"`
	ClosedByMemberID *string          `json:"closed_by_member_id"`
	ClosedAt         *string          `json:"closed_at"`
	ReplyStatus      *string          `json:"reply_status"`
	ReplyMessageID   *string          `json:"reply_message_id"`
}

type QuestionBatchAnswer struct {
	SourceMessageID  string           `json:"source_message_id"`
	Questions        []Question       `json:"questions"`
	Answers          []QuestionAnswer `json:"answers"`
	ClosedByMemberID string           `json:"closed_by_member_id"`
}

// Question is one question with its choices; free text is always allowed.
type Question struct {
	ID          string           `json:"id"`
	Prompt      string           `json:"prompt"`
	Choices     []QuestionChoice `json:"choices"`
	MultiSelect bool             `json:"multi_select"`
}

// QuestionChoice is one choice. Recommended labels it; it is never selected
// or submitted by itself.
type QuestionChoice struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Recommended bool   `json:"recommended"`
}

// QuestionAnswer is one submitted answer: the chosen choice IDs in choice
// order and the custom text, empty when none was given.
type QuestionAnswer struct {
	QuestionID string   `json:"question_id"`
	ChoiceIDs  []string `json:"choice_ids"`
	Text       string   `json:"text"`
}

// TerminalQuestionBatchForMeasure fills the longest fixed terminal metadata
// a batch can have (not its answers, unknown at send), so admission can check
// that the receipt stays within max_tool_result_bytes once the batch closes.
func TerminalQuestionBatchForMeasure(batch QuestionBatch, messageID string) QuestionBatch {
	state, status, closedAt := "withdrawn", "sent", "2006-01-02T15:04:05.999999999Z"
	answerer, reply := batch.AnswererMemberID, messageID
	batch.State, batch.Sequence = state, math.MaxInt64
	batch.ClosedByMemberID, batch.ClosedAt = &answerer, &closedAt
	batch.ReplyStatus, batch.ReplyMessageID = &status, &reply
	return batch
}

// SearchExcerpt is where a search result matched. Ranges are sorted,
// non-overlapping, half-open [start, end) positions in Unicode code points
// within Text.
type SearchExcerpt struct {
	Text   string   `json:"text"`
	Ranges [][2]int `json:"ranges"`
	// TextStart is the excerpt's code-point offset into the message text, so
	// mention spans can be placed in it.
	TextStart int  `json:"text_start"`
	CutBefore bool `json:"cut_before"`
	CutAfter  bool `json:"cut_after"`
}

// Mention is one annotated span of a message's text: start and length in
// code points, the member or channel it names, and that target's current (or
// last known) name. A deleted channel has state "deleted" and a null name;
// readers then show the stored span text.
type Mention struct {
	Start  int     `json:"start"`
	Length int     `json:"length"`
	Kind   string  `json:"kind"`
	ID     string  `json:"id"`
	Name   *string `json:"name"`
	State  string  `json:"state"`
	Source string  `json:"source"`
}

// SendReceiptBytes bounds the complete new-send receipt in every first-party
// model-facing encoding, including the bounded fields added by adapters.
//
// Decision: encode the real document, then its JSON line as tool text, before
// admission commits. Serves: a new send fits one result without losing fields.
// Evidence: recipient read-state rows, selectors and nested string escaping
// are absent from a text-length estimate. Alternatives: a guessed reserve
// misses those costs; refusing after commit misreports an admitted message.
// Cost: two encodings inside admission, and wire-envelope drift tests. Cleanup
// diagnostics and later reads/replays stay whole under the oversized rule.
func SendReceiptBytes(message Message, key string) (int64, error) {
	receipt := map[string]any{
		"message": message, "idempotency_replayed": false, "idempotency_key": key,
		"push": false, "access": "pull_only", "presence_scope": "latest_verified_call",
	}
	var line bytes.Buffer
	encoder := json.NewEncoder(&line)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(receipt); err != nil {
		return 0, err
	}
	text := strings.TrimSuffix(line.String(), "\n")
	encoded, err := json.Marshal(text) // SDK and bridge string escaping
	if err != nil {
		return 0, err
	}
	return int64(len(encoded) + maximumEnvelopeBytes), nil
}

// MCPEmptyTextResultBytes declares the empty result for the longest first-party
// MCP implementation, teamup-copilot-managed v1, on the newer protocol.
// Keeping it separate lets SDK drift tests check this wrapper independently
// of a larger bridge envelope that might otherwise hide an underestimate.
func MCPEmptyTextResultBytes() int {
	wrapper := map[string]any{"content": []any{map[string]any{"type": "text", "text": ""}}, "_meta": map[string]any{"io.modelcontextprotocol/serverInfo": map[string]any{"name": "teamup-copilot-managed", "version": "1"}}, "resultType": "complete"}
	encoded, err := json.Marshal(wrapper)
	if err != nil {
		panic(err)
	} // fixed, JSON-encodable declaration
	return len(encoded)
}

// The longest first-party MCP implementation is teamup-copilot-managed, v1.
// The other encodings are bridge frames (128 ASCII ID bytes), hold frames
// (uint64 IDs), and a one-call JSON string. Model-result budgets exclude the
// JSON-RPC request-ID envelope. Tests pin these declarations to real encoders.
var maximumEnvelopeBytes = func() int {
	wrappers := []any{
		map[string]any{"version": 1, "kind": "response", "id": strings.Repeat("x", 128), "payload": ""},
		map[string]any{"kind": "tool_response", "id": uint64(math.MaxUint64), "result": ""},
	}
	maximum := MCPEmptyTextResultBytes() - 2 + 1 // replace empty text; include newline
	for _, wrapper := range wrappers {
		encoded, err := json.Marshal(wrapper)
		if err != nil {
			panic(err)
		} // fixed, JSON-encodable declarations
		if n := len(encoded) - 2 + 1; n > maximum {
			maximum = n
		}
	}
	return maximum
}()

// MinimumSendReceiptBytes derives the configuration cross-rule: one maximal
// ordinary-text message to one recipient, with full IDs, reply ID, timestamp,
// sequence and a maximal key, plus the given number of worst-case attachments.
// Escaping, selectors and larger recipient sets in the text are checked per
// actual admission, not banned by a content restriction. Attachment metadata
// is bounded, so its worst case is measured here with the real encoders: each
// further identical attachment adds the same bytes, so two encodings give the
// exact total for any count. ok is false when the total overflows int64.
func MinimumSendReceiptBytes(textBytes, attachments int64) (int64, bool) {
	id := strings.Repeat("0", 26)
	reply := "msg_" + id
	message := Message{ID: reply, AcceptedSequence: math.MaxInt64,
		SenderMemberID: "mem_" + id, ChannelID: "chn_" + id,
		RecipientMemberIDs: []string{"mem_" + id}, Content: Content{Format: "text/markdown"},
		Priority: "urgent", ReplyToMessageID: &reply, CreatedAt: "9999-12-31T23:59:59.999999999Z",
		ReadState: []ReadState{{MemberID: "mem_" + id}}, Attachments: []Attachment{},
	}
	receipt := func(count int) int64 {
		message.Attachments = make([]Attachment, count)
		for index := range message.Attachments {
			message.Attachments[index] = worstAttachment
		}
		n, err := SendReceiptBytes(message, strings.Repeat("x", 128))
		if err != nil {
			panic(err)
		}
		return n
	}
	total := receipt(0)
	if attachments > 0 {
		one := receipt(1)
		each := receipt(2) - one
		if attachments-1 > (math.MaxInt64-one)/each {
			return 0, false
		}
		total = one + (attachments-1)*each
	}
	if textBytes > math.MaxInt64-total {
		return 0, false
	}
	return total + textBytes, true // ordinary ASCII adds one encoded byte per text byte
}

// worstAttachment has the longest encoding any admitted attachment can have:
// file name and media type filled with the character the receipt encoders
// expand most (measured, not assumed), the largest size and a SHA-256.
var worstAttachment = func() Attachment {
	costliest := func(limit int, candidates []string) string {
		best, bestBytes := "", -1
		for _, candidate := range candidates {
			value := strings.Repeat(candidate, limit/len(candidate))
			n, err := SendReceiptBytes(Message{Attachments: []Attachment{{FileName: value}}}, "")
			if err != nil {
				panic(err)
			}
			if int(n) > bestBytes {
				best, bestBytes = value, int(n)
			}
		}
		return best
	}
	// File names exclude NUL, '/' and control characters; media types are
	// restricted-name characters. Every other ASCII byte and the characters
	// JSON encoders escape are candidates.
	var names, types []string
	for b := 0x20; b < 0x7f; b++ {
		if b != '/' {
			names = append(names, string(rune(b)))
		}
	}
	names = append(names, "\u2028", "\u2029", "\ufffd")
	for _, b := range "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789!#$&-^_.+" {
		types = append(types, string(b))
	}
	return Attachment{ID: "att_" + strings.Repeat("0", 26),
		FileName: costliest(MaxAttachmentFileNameBytes, names), MediaType: costliest(MaxAttachmentMediaTypeBytes, types),
		SizeBytes: math.MaxInt64, SHA256: strings.Repeat("0", 64), Removed: false} // "false" is the longer boolean
}()
