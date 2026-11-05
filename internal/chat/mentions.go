package chat

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/messagewire"
)

// MentionSpan is one annotation in a send request: Length code points of the
// text from Start, naming the member or channel TargetID.
type MentionSpan struct {
	Start    int
	Length   int
	Kind     string
	TargetID string
}

// Mention is a stored annotation with its target's current, or last known,
// name. A deleted channel has state "deleted" and no name.
type Mention struct {
	MentionSpan
	Name   *string
	State  string
	Source string
}

// ParseMentions decodes a send's raw mentions strictly: absent is none, and
// JSON null, for the list or any field, is refused, as are unknown fields.
func ParseMentions(raw json.RawMessage) ([]MentionSpan, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, errors.New("mentions must be an array; omit it for none")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("invalid mentions: %w", err)
	}
	spans := make([]MentionSpan, 0, len(items))
	for index, item := range items {
		var wire struct {
			Start  *int    `json:"start"`
			Length *int    `json:"length"`
			Kind   *string `json:"kind"`
			ID     *string `json:"id"`
		}
		if err := strictDecode(item, &wire); err != nil {
			return nil, fmt.Errorf("invalid mention %d: %w", index+1, err)
		}
		if wire.Start == nil || wire.Length == nil || wire.Kind == nil || wire.ID == nil {
			return nil, fmt.Errorf("invalid mention %d: start, length, kind and id are required and must not be null", index+1)
		}
		spans = append(spans, MentionSpan{Start: *wire.Start, Length: *wire.Length, Kind: *wire.Kind, TargetID: *wire.ID})
	}
	return spans, nil
}

// canonicalMention is the stored and digested form of one span.
type canonicalMention struct {
	Start  int    `json:"start"`
	Length int    `json:"length"`
	Kind   string `json:"kind"`
	ID     string `json:"id"`
}

// canonicalMentions validates spans against text and returns their canonical
// JSON, or nil when there are none, so a send without mentions digests and
// counts exactly as before. The targets' existence is checked in the
// admission transaction, after the replay lookup.
func canonicalMentions(text string, spans []MentionSpan) (json.RawMessage, error) {
	if len(spans) == 0 {
		return nil, nil
	}
	runes := []rune(text)
	canonical := make([]canonicalMention, 0, len(spans))
	end := 0
	for index, span := range spans {
		var sigil rune
		switch span.Kind {
		case "member":
			sigil = '@'
			if identity.Validate(span.TargetID, "mem") != nil {
				return nil, fmt.Errorf("mention %d: id must be a full mem_ ID", index+1)
			}
		case "channel":
			sigil = '#'
			if identity.Validate(span.TargetID, "chn") != nil {
				return nil, fmt.Errorf("mention %d: id must be a full chn_ ID", index+1)
			}
		default:
			return nil, fmt.Errorf("mention %d: kind must be member or channel", index+1)
		}
		if span.Start < 0 || span.Length < 2 || span.Start > len(runes)-span.Length {
			return nil, fmt.Errorf("mention %d: the span must be at least 2 code points inside the text", index+1)
		}
		if span.Start < end {
			return nil, fmt.Errorf("mention %d: spans must be sorted and must not overlap", index+1)
		}
		if runes[span.Start] != sigil {
			return nil, fmt.Errorf("mention %d: a %s span must begin with %q", index+1, span.Kind, sigil)
		}
		end = span.Start + span.Length
		canonical = append(canonical, canonicalMention{Start: span.Start, Length: span.Length, Kind: span.Kind, ID: span.TargetID})
	}
	return json.Marshal(canonical)
}

// validateMentionTargetsTx requires every target to exist: a member in any
// membership state, or a channel, archived or not.
func validateMentionTargetsTx(ctx context.Context, tx *sql.Tx, text string, spans []MentionSpan) error {
	runes := []rune(text)
	for index, span := range spans {
		query := "SELECT 1 FROM members WHERE member_id = ? AND kind<>'system'"
		if span.Kind == "channel" {
			predicate, _ := readableChannelSQL("channels", EventViewer{})
			query = "SELECT 1 FROM channels WHERE channel_id = ? AND " + predicate
		}
		var exists int
		if err := tx.QueryRowContext(ctx, query, span.TargetID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
			// Name the span itself: a client that sorted its own entries
			// finds it by text and offset, not only by position here.
			return fmt.Errorf("%w: mention %d (%q at code point %d) names no existing %s", ErrInvalidRequest,
				index+1, string(runes[span.Start:span.Start+span.Length]), span.Start, span.Kind)
		} else if err != nil {
			return fmt.Errorf("validate mention target: %w", err)
		}
	}
	return nil
}

// insertMentionsTx stores a message's annotations in text order. Author rows
// have no rule; backfill rows carry the rule that matched them.
func insertMentionsTx(ctx context.Context, tx *sql.Tx, messageID string, spans []MentionSpan, source string, ruleIDs []string, createdAtUS int64) error {
	for position, span := range spans {
		var rule any
		if source == "backfill" {
			rule = ruleIDs[position]
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO message_mentions(
message_id, position, start, length, kind, target_id, source, rule_id, created_at_us, accepted_sequence)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, (SELECT accepted_sequence FROM messages WHERE message_id = ?))`, messageID, position, span.Start, span.Length, span.Kind, span.TargetID,
			source, rule, createdAtUS, messageID); err != nil {
			return fmt.Errorf("insert message mention: %w", err)
		}
	}
	return nil
}

// loadMessageMentions reads a message's annotations with each target's
// current name and state. A channel deleted since is kept and read as
// deleted, with no name.
func loadMessageMentions(ctx context.Context, database queryer, messageID string) ([]Mention, error) {
	rows, err := database.QueryContext(ctx, `SELECT mm.start, mm.length, mm.kind, mm.target_id, mm.source,
m.display_name, m.status, c.name, c.status
FROM message_mentions mm
LEFT JOIN members m ON mm.kind = 'member' AND m.member_id = mm.target_id
LEFT JOIN channels c ON mm.kind = 'channel' AND c.channel_id = mm.target_id AND NOT EXISTS(SELECT 1 FROM channel_deletions cd WHERE cd.channel_id=c.channel_id)
WHERE mm.message_id = ? ORDER BY mm.position`, messageID)
	if err != nil {
		return nil, fmt.Errorf("load message mentions: %w", err)
	}
	defer rows.Close()
	mentions := []Mention{}
	for rows.Next() {
		var mention Mention
		var memberName, memberStatus, channelName, channelStatus sql.NullString
		if err := rows.Scan(&mention.Start, &mention.Length, &mention.Kind, &mention.TargetID, &mention.Source,
			&memberName, &memberStatus, &channelName, &channelStatus); err != nil {
			return nil, fmt.Errorf("scan message mention: %w", err)
		}
		switch {
		case mention.Kind == "member" && memberName.Valid:
			name := memberName.String
			mention.Name, mention.State = &name, memberStatus.String
		case mention.Kind == "member":
			return nil, fmt.Errorf("%w: mention of unknown member %s", ErrInvariant, mention.TargetID)
		case channelName.Valid:
			name := channelName.String
			mention.Name, mention.State = &name, channelStatus.String
		default:
			mention.State = "deleted"
		}
		mentions = append(mentions, mention)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load message mentions: %w", err)
	}
	return mentions, nil
}

// mentionDocuments is the wire form of a message's annotations, an empty
// array when there are none.
func mentionDocuments(mentions []Mention) []messagewire.Mention {
	documents := make([]messagewire.Mention, 0, len(mentions))
	for _, mention := range mentions {
		var name *string
		if mention.Name != nil {
			copied := *mention.Name
			name = &copied
		}
		documents = append(documents, messagewire.Mention{Start: mention.Start, Length: mention.Length, Kind: mention.Kind,
			ID: mention.TargetID, Name: name, State: mention.State, Source: mention.Source})
	}
	return documents
}

// mentionRuneSpans are a message's annotations as [start, end) code points.
func mentionRuneSpans(mentions []Mention) [][2]int {
	spans := make([][2]int, 0, len(mentions))
	for _, mention := range mentions {
		spans = append(spans, [2]int{mention.Start, mention.Start + mention.Length})
	}
	return spans
}
