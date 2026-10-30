package connectorchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/emoji"
	"github.com/4piu/agent-teamup/internal/identity"
)

const (
	ToolReactAdd    = "react_add"
	ToolReactRemove = "react_remove"
	ToolReactions   = "reactions"
)

// ReactionTools lists the reaction tools in registration order.
var ReactionTools = []string{ToolReactAdd, ToolReactRemove, ToolReactions}

const reactionNotice = " A reaction lands with the recipient's next batch, so it is no substitute for a reply someone has to act on."

var reactionDescriptions = map[string]string{
	ToolReactAdd:    "Add your emoji reaction to a Teamup message: exactly one standard emoji, fully qualified (❤️ is U+2764 U+FE0F)." + reactionNotice + " Adding one already there changes nothing. Reuse the exact idempotency_key and fields after an uncertain response.",
	ToolReactRemove: "Remove your emoji reaction from a Teamup message. Removing one that is not there changes nothing. Reuse the exact idempotency_key and fields after an uncertain response.",
	ToolReactions:   "List a Teamup message's reactions: without emoji, every emoji with its count and first reactors; with emoji, who reacted with it, with member IDs. Follow the returned cursor for more; if the reactions changed meanwhile, start again without it." + reactionNotice,
}

// ReactionToolDescription returns the model-facing description of one
// reaction tool, shared by every adapter.
func ReactionToolDescription(name string) string { return reactionDescriptions[name] }

type ReactInput struct {
	MessageID      string `json:"message_id" jsonschema:"full msg_ ID of the message"`
	Emoji          string `json:"emoji" jsonschema:"exactly one standard emoji, fully qualified, such as 👍 or ❤️"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"caller-chosen operation ID; reuse this exact value and the same fields when retrying an uncertain call"`
}

type ReactionsRequest struct {
	MessageID string `json:"message_id" jsonschema:"full msg_ ID of the message"`
	Emoji     string `json:"emoji,omitempty" jsonschema:"list who reacted with this emoji; omit to list every emoji"`
	Cursor    string `json:"cursor,omitempty" jsonschema:"cursor from the previous reactions page; omit for the first page"`
}

// MailboxReactionsRoom is what the reaction tools need from a room: one
// idempotent change, and one page of a listing.
type MailboxReactionsRoom interface {
	React(ctx context.Context, remove bool, messageID, emoji, key string) (map[string]any, error)
	Reactions(ctx context.Context, messageID, emoji, cursor string, limit int) (map[string]any, error)
}

// ReactionTool reports whether method is one of the three reaction tools.
func ReactionTool(method string) bool {
	return method == ToolReactAdd || method == ToolReactRemove || method == ToolReactions
}

// ValidateReactionTool checks a reaction tool's input before any acquisition.
func ValidateReactionTool(method string, raw []byte) error {
	if len(raw) == 0 || len(raw) > MaximumToolInputBytes {
		return errors.New("Teamup tool input must be bounded JSON")
	}
	switch method {
	case ToolReactAdd, ToolReactRemove:
		var input ReactInput
		if err := decodeOneCallInput(raw, &input); err != nil {
			return err
		}
		if err := validReactionTarget(input.MessageID, input.Emoji, false); err != nil {
			return err
		}
		if !ValidIdempotencyKey(input.IdempotencyKey) {
			return errors.New("idempotency_key must be 1-128 ASCII letters, digits, '.', '_', '~', or '-'")
		}
		return nil
	case ToolReactions:
		var input ReactionsRequest
		if err := decodeOneCallInput(raw, &input); err != nil {
			return err
		}
		return validReactionTarget(input.MessageID, input.Emoji, true)
	}
	return ErrUnsupportedToolMethod
}

func validReactionTarget(messageID, value string, optional bool) error {
	if identity.Validate(messageID, "msg") != nil {
		return errors.New("message_id must be a full msg_ ID")
	}
	if optional && value == "" {
		return nil
	}
	if !emoji.Valid(value) {
		return errors.New("emoji must be exactly one standard emoji, fully qualified (❤️ is U+2764 U+FE0F)")
	}
	return nil
}

// ExecuteReactionTool runs one reaction tool and renders its one result.
func ExecuteReactionTool(ctx context.Context, room MailboxReactionsRoom, method string, raw []byte, p MailboxPresentation) (RenderedMailbox, error) {
	if err := ValidateReactionTool(method, raw); err != nil {
		return RenderedMailbox{}, err
	}
	if method == ToolReactions {
		var input ReactionsRequest
		_ = decodeOneCallInput(raw, &input)
		return renderReactionsListing(ctx, room, input, p)
	}
	var input ReactInput
	_ = decodeOneCallInput(raw, &input)
	remove := method == ToolReactRemove
	receipt, err := room.React(Use(ctx), remove, input.MessageID, input.Emoji, input.IdempotencyKey)
	if err != nil {
		var answered interface{ APIErrorCode() string }
		if !errors.As(err, &answered) {
			// No answer from the core: the change may or may not have been made.
			return RenderedMailbox{}, fmt.Errorf("outcome unknown: Teamup did not answer (%w). Retry with the same idempotency_key and fields: a change that was made is reported, not repeated", err)
		}
		return RenderedMailbox{}, err
	}
	changed, ok := receipt["changed"].(bool)
	if !ok {
		return RenderedMailbox{}, errors.New("the reaction was handled, but its receipt could not be read; list it with the reactions tool")
	}
	var text string
	switch {
	case !remove && changed:
		text = fmt.Sprintf("Reacted %s to %s (added)", input.Emoji, input.MessageID)
	case !remove:
		text = fmt.Sprintf("Reacted %s to %s (already there)", input.Emoji, input.MessageID)
	case changed:
		text = fmt.Sprintf("Removed %s from %s (removed)", input.Emoji, input.MessageID)
	default:
		text = fmt.Sprintf("Removed %s from %s (was not there)", input.Emoji, input.MessageID)
	}
	return renderReactionText(text, p, false)
}

func renderReactionText(text string, p MailboxPresentation, oversized bool) (RenderedMailbox, error) {
	if p.MaxBytes <= 0 || p.EncodedSize == nil {
		return RenderedMailbox{}, errors.New("reaction rendering requires a positive byte budget and an output encoder")
	}
	size, err := p.EncodedSize(text)
	if err != nil {
		return RenderedMailbox{}, err
	}
	return RenderedMailbox{Text: text, EncodedBytes: size, Oversized: oversized, PresentedIDs: []string{}}, nil
}

type reactionsPage struct {
	Sequence int64 `json:"sequence"`
	Items    []struct {
		Emoji       string   `json:"emoji"`
		Count       int64    `json:"count"`
		MemberIDs   []string `json:"member_ids"`
		MoreMembers int64    `json:"more_members"`
		MemberID    string   `json:"member_id"`
		DisplayName string   `json:"display_name"`
		Membership  string   `json:"membership"`
		CreatedAt   string   `json:"created_at"`
	} `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

// renderReactionsListing reads one page and presents as much of it as the
// budget allows. A smaller page is read again rather than cutting one, so the
// core's cursor always continues right after the last presented item.
func renderReactionsListing(ctx context.Context, room MailboxReactionsRoom, input ReactionsRequest, p MailboxPresentation) (RenderedMailbox, error) {
	limit := 0 // the core's default page
	for attempt := 0; ; attempt++ {
		document, err := room.Reactions(ctx, input.MessageID, input.Emoji, input.Cursor, limit)
		if err != nil {
			var answered interface{ APIErrorCode() string }
			if errors.As(err, &answered) && answered.APIErrorCode() == "reactions_changed" {
				return RenderedMailbox{}, fmt.Errorf("%w; the reactions changed since this listing began: call reactions again without cursor", err)
			}
			return RenderedMailbox{}, err
		}
		p, err = p.resolved()
		if err != nil {
			return RenderedMailbox{}, err
		}
		var page reactionsPage
		if err := decodeRenderDocument(document, &page); err != nil {
			return RenderedMailbox{}, err
		}
		rendered, err := renderReactionsPage(input, page, len(page.Items), page.NextCursor, p)
		if err != nil {
			return RenderedMailbox{}, err
		}
		if rendered.EncodedBytes <= p.MaxBytes {
			return rendered, nil
		}
		if len(page.Items) <= 1 || attempt == 2 {
			// One item that does not fit is still presented whole, marked.
			return renderReactionText(rendered.Text, p, true)
		}
		// Measure how many items fit with a cursor line, then read exactly
		// that many so the core's own cursor follows the last one shown.
		placeholder := strings.Repeat("x", 160)
		if page.NextCursor != nil && len(*page.NextCursor) > len(placeholder) {
			placeholder = *page.NextCursor
		}
		limit = 1
		for count := len(page.Items) - 1; count > 1; count-- {
			candidate, err := renderReactionsPage(input, page, count, &placeholder, p)
			if err != nil {
				return RenderedMailbox{}, err
			}
			if candidate.EncodedBytes <= p.MaxBytes {
				limit = count
				break
			}
		}
	}
}

func renderReactionsPage(input ReactionsRequest, page reactionsPage, count int, next *string, p MailboxPresentation) (RenderedMailbox, error) {
	var text strings.Builder
	items := page.Items[:count]
	if input.Emoji == "" {
		fmt.Fprintf(&text, "Reactions on %s (reactions sequence %d)\n", input.MessageID, page.Sequence)
		if len(items) == 0 {
			text.WriteString("No reactions.\n")
		}
		for _, item := range items {
			names := make([]string, 0, len(item.MemberIDs)+1)
			for _, id := range item.MemberIDs {
				names = append(names, reactorName(id, nil, p.Members))
			}
			if item.MoreMembers > 0 {
				names = append(names, fmt.Sprintf("+%d", item.MoreMembers))
			}
			fmt.Fprintf(&text, "%s %d: %s\n", item.Emoji, item.Count, strings.Join(names, ", "))
		}
	} else {
		fmt.Fprintf(&text, "Reactions %s on %s (reactions sequence %d)\n", input.Emoji, input.MessageID, page.Sequence)
		if len(items) == 0 {
			text.WriteString("No one reacted with it.\n")
		}
		for _, item := range items {
			name := singleLine(item.DisplayName)
			if item.Membership == "dismissed" {
				name += " (dismissed)"
			}
			when := item.CreatedAt
			if parsed, err := time.Parse(time.RFC3339Nano, item.CreatedAt); err == nil {
				when = parsed.UTC().Format("2006-01-02 15:04 UTC")
			}
			fmt.Fprintf(&text, "%s = %s · %s\n", name, item.MemberID, when)
		}
	}
	if next != nil {
		continuation, err := json.Marshal(ReactionsRequest{MessageID: input.MessageID, Emoji: input.Emoji, Cursor: *next})
		if err != nil {
			return RenderedMailbox{}, err
		}
		fmt.Fprintf(&text, "More reactions: call reactions with %s.", continuation)
	} else {
		text.WriteString("No more reactions.")
	}
	return renderReactionText(text.String(), p, false)
}
