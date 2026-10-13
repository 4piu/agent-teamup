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

type ReadState struct {
	MemberID       string  `json:"member_id"`
	State          string  `json:"state"`
	SeenAt         *string `json:"seen_at,omitempty"`
	AcknowledgedAt *string `json:"acknowledged_at,omitempty"`
	ClosedReason   *string `json:"closed_reason,omitempty"`
	ClosedAt       *string `json:"closed_at,omitempty"`
}

type Message struct {
	ID                 string          `json:"id"`
	AcceptedSequence   int64           `json:"accepted_sequence"`
	SenderMemberID     string          `json:"sender_member_id"`
	ChannelID          string          `json:"channel_id"`
	RecipientMemberIDs []string        `json:"recipient_member_ids"`
	Content            Content         `json:"content"`
	Priority           string          `json:"priority"`
	ReplyToMessageID   *string         `json:"reply_to_message_id"`
	SelectorProvenance json.RawMessage `json:"selector_provenance"`
	CreatedAt          string          `json:"created_at"`
	Source             *Source         `json:"source"`
	ReadState          []ReadState     `json:"read_state"`
	// SearchExcerpt is present only in search results.
	SearchExcerpt *SearchExcerpt `json:"search_excerpt,omitempty"`
}

// SearchExcerpt is where a search result matched. Ranges are sorted,
// non-overlapping, half-open [start, end) positions in Unicode code points
// within Text.
type SearchExcerpt struct {
	Text      string   `json:"text"`
	Ranges    [][2]int `json:"ranges"`
	CutBefore bool     `json:"cut_before"`
	CutAfter  bool     `json:"cut_after"`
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
// sequence and a maximal key. Escaping, selectors and larger recipient sets
// are checked per actual admission, not banned by a content restriction.
func MinimumSendReceiptBytes(textBytes int64) int64 {
	id := strings.Repeat("0", 26)
	reply := "msg_" + id
	message := Message{ID: reply, AcceptedSequence: math.MaxInt64,
		SenderMemberID: "mem_" + id, ChannelID: "chn_" + id,
		RecipientMemberIDs: []string{"mem_" + id}, Content: Content{Format: "text/markdown"},
		Priority: "priority", ReplyToMessageID: &reply, CreatedAt: "9999-12-31T23:59:59.999999999Z",
		ReadState: []ReadState{{MemberID: "mem_" + id, State: "unread"}},
	}
	n, err := SendReceiptBytes(message, strings.Repeat("x", 128))
	if err != nil {
		panic(err)
	}
	return n + textBytes // ordinary ASCII adds one encoded byte per text byte
}
