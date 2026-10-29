package connectorchat

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/settings"
)

// MailboxPresentation supplies names separately from immutable message
// documents. EncodedSize must measure the complete model-facing output using
// its actual encoder, including the result or bridge frame around Text.
type MailboxPresentation struct {
	SelfMemberID string
	Members      []Member
	ChannelNames map[string]string
	ExcerptBytes int
	MaxBytes     int
	EncodedSize  func(text string) (int, error)
	// ResolveSettings supplies the snapshot from the session generation that
	// served the operation, after the request returns and before rendering.
	ResolveSettings func() (settings.Settings, error)
	// AttachmentsDir is the absolute directory of attachment files; each
	// rendered attachment names its file there.
	AttachmentsDir string
}

func (p MailboxPresentation) resolved() (MailboxPresentation, error) {
	if p.ResolveSettings == nil {
		return p, nil
	}
	value, err := p.ResolveSettings()
	if err != nil {
		return MailboxPresentation{}, err
	}
	p.ExcerptBytes = int(value.ExcerptBytes)
	p.MaxBytes = int(value.MaxToolResultBytes)
	return p, nil
}

// RenderedMailbox keeps selection metadata for the adapter. Only Text is
// presented to the model: it already carries the continuation and read hints.
// PresentedIDs is not an acknowledgment and must never be used as one.
type RenderedMailbox struct {
	RoomPolicyRead            bool // explicit whole room read, including uninitialized revision zero
	PresentedRoomInstructions *PresentedRoomInstructions
	PresentedBuildNotice      *BuildNotice
	Text                      string
	NextAfterSequence         int64
	HasMore                   bool
	PresentedIDs              []string
	// Complete contains only final, whole message bodies, after mention
	// expansion and output budgeting. AllComplete retains the staged wake
	// path's aggregate check until that path is removed.
	Complete                 []ReadAheadItem
	AllComplete              bool
	Oversized                bool
	EncodedBytes             int
	HistoryContinuation      *HistoryRequest
	SnapshotContinuation     *SnapshotCursor
	InstructionsContinuation *ReadInstructionsRequest
	PresentedInstructions    []Instruction
}

type renderedEntry struct {
	id       string
	sequence int64
	created  time.Time
	message  *renderMessage
	notice   *renderNotice
}

type renderMessage struct {
	ID           string    `json:"id"`
	Sequence     int64     `json:"accepted_sequence"`
	SenderID     string    `json:"sender_member_id"`
	ChannelID    string    `json:"channel_id"`
	RecipientIDs []string  `json:"recipient_member_ids"`
	Priority     string    `json:"priority"`
	Complete     *bool     `json:"complete"`
	ReplyID      string    `json:"reply_to_message_id"`
	Created      time.Time `json:"created_at"`
	Content      struct {
		Text string `json:"text"`
	} `json:"content"`
	ReadState []struct {
		MemberID string     `json:"member_id"`
		State    string     `json:"state"`
		Reason   string     `json:"closed_reason"`
		SeenAt   *time.Time `json:"seen_at"`
	} `json:"read_state"`
	SearchExcerpt *renderSearchExcerpt `json:"search_excerpt"`
	Attachments   []renderAttachment   `json:"attachments"`
	Reactions     renderReactions      `json:"reactions"`
	QuestionBatch *renderQuestionBatch `json:"question_batch"`
	Mentions      []renderMention      `json:"mentions"`
}

type renderAttachment struct {
	ID        string `json:"id"`
	FileName  string `json:"file_name"`
	MediaType string `json:"media_type"`
	SizeBytes int64  `json:"size_bytes"`
	Removed   bool   `json:"removed"`
}

type renderSearchExcerpt struct {
	Text      string  `json:"text"`
	Ranges    [][]int `json:"ranges"`
	TextStart int     `json:"text_start"`
	CutBefore bool    `json:"cut_before"`
	CutAfter  bool    `json:"cut_after"`
}

type renderActivityReason struct {
	Code    string     `json:"code"`
	Summary string     `json:"summary"`
	RetryAt *time.Time `json:"retry_at"`
}

type renderNotice struct {
	ID       string    `json:"id"`
	Sequence int64     `json:"sequence"`
	Kind     string    `json:"kind"`
	Created  time.Time `json:"created_at"`
	Body     struct {
		MessageID      string                `json:"message_id"`
		ChannelID      string                `json:"channel_id"`
		ChannelName    string                `json:"channel_name"`
		RecipientID    string                `json:"recipient_member_id"`
		RecipientLabel string                `json:"recipient_label"`
		SenderID       string                `json:"sender_member_id"`
		SenderLabel    string                `json:"sender_label"`
		Reason         string                `json:"closed_reason"`
		Excerpt        string                `json:"excerpt"`
		FullBytes      int                   `json:"excerpt_of_bytes"`
		ReplyBy        time.Time             `json:"reply_by"`
		TextBytes      *int                  `json:"text_bytes"`
		Reminded       *bool                 `json:"reminded"`
		ReadState      string                `json:"read_state"`
		Presence       string                `json:"presence"`
		Paused         *bool                 `json:"paused"`
		ActivityStatus string                `json:"activity_status"`
		ActivityReason *renderActivityReason `json:"activity_reason"`
		ActivityAt     *time.Time            `json:"activity_observed_at"`
		Kind           string                `json:"kind"`
	} `json:"body"`
}

// RenderMailboxPage selects an in-order prefix of the mixed HTTP page. Each
// candidate includes its own identity legend and continuation before measuring
// it, so a withheld item never advances the model's cursor.
//
// Decision: the adapter supplies its real encoder's byte measurement. Serves:
// one exact result budget across text tools and differently framed bridges.
// Evidence: those transports wrap text differently, and JSON expands quotes
// and control characters. Alternative: a fixed reserve cannot measure them.
// Cost: one pure size callback; selection and formatting remain shared.
func RenderMailboxPage(page MailboxPage, query MailboxRequest, presentation MailboxPresentation) (RenderedMailbox, error) {
	var err error
	presentation, err = presentation.resolved()
	if err != nil {
		return RenderedMailbox{}, err
	}
	return renderMailbox(page, query, presentation, false)
}

// RenderFullMessage never substitutes an excerpt when the current budget was
// lowered. A whole result above that budget is marked oversized and measured
// so the adapter can derive a transport capacity for it.
func RenderFullMessage(document map[string]any, presentation MailboxPresentation) (RenderedMailbox, error) {
	var err error
	presentation, err = presentation.resolved()
	if err != nil {
		return RenderedMailbox{}, err
	}
	return renderMailbox(MailboxPage{Messages: []map[string]any{document}}, MailboxRequest{}, presentation, true)
}

// RenderFullNotice presents the entire self-contained notice, including after
// the original message was purged. Its stored excerpt is part of the notice,
// not a substitute for the original message's full-content read.
func RenderFullNotice(document map[string]any, presentation MailboxPresentation) (RenderedMailbox, error) {
	var err error
	presentation, err = presentation.resolved()
	if err != nil {
		return RenderedMailbox{}, err
	}
	return renderMailbox(MailboxPage{Notices: []map[string]any{document}}, MailboxRequest{}, presentation, true)
}

func renderMailbox(page MailboxPage, query MailboxRequest, p MailboxPresentation, full bool) (RenderedMailbox, error) {
	if p.MaxBytes <= 0 || p.EncodedSize == nil || (!full && p.ExcerptBytes <= 0) {
		return RenderedMailbox{}, errors.New("mailbox rendering requires a positive byte budget, an output encoder and an excerpt size")
	}
	if _, err := MailboxQuery(query); err != nil {
		return RenderedMailbox{}, err
	}
	entries, err := decodeRenderEntries(page, query.AfterSequence)
	if err != nil {
		return RenderedMailbox{}, err
	}
	var best RenderedMailbox
	found := false
	// Footer size can shrink on the last item, so evaluate every prefix rather
	// than assuming that encoded sizes are monotonically increasing.
	start := 1
	if len(entries) == 0 {
		start = 0
	}
	selected := 0
	for count := start; count <= len(entries); count++ {
		candidate, err := renderMailboxPrefix(entries[:count], query, p, full, page.HasMore || count < len(entries), false)
		if err != nil {
			return RenderedMailbox{}, err
		}
		if candidate.EncodedBytes <= p.MaxBytes {
			best, found, selected = candidate, true, count
		}
	}
	if found {
		return fitReactions(entries[:selected], best, p.MaxBytes, func(plan reactionPlan) (RenderedMailbox, error) {
			return renderMessagePrefix(entries[:selected], query, p, full, page.HasMore || selected < len(entries), false, nil, plan, nil)
		})
	}
	count := 1
	if len(entries) == 0 {
		count = 0
	}
	return renderMailboxPrefix(entries[:count], query, p, full, page.HasMore || count < len(entries), true)
}

func decodeRenderEntries(page MailboxPage, after int64) ([]renderedEntry, error) {
	entries := make([]renderedEntry, 0, len(page.Messages)+len(page.Notices))
	for _, document := range page.Messages {
		var message renderMessage
		if err := decodeRenderDocument(document, &message); err != nil {
			return nil, err
		}
		if message.ID == "" || message.SenderID == "" || message.ChannelID == "" || len(message.RecipientIDs) == 0 || message.Created.IsZero() || !utf8.ValidString(message.Content.Text) {
			return nil, errors.New("Teamup message omitted its presentation identity, timestamp or recipients")
		}
		for _, state := range message.ReadState {
			if state.MemberID == "" || (state.State != "unread" && state.State != "acknowledged" && state.State != "closed") {
				return nil, errors.New("Teamup message has invalid read state")
			}
		}
		entries = append(entries, renderedEntry{id: message.ID, sequence: message.Sequence, created: message.Created.UTC(), message: &message})
	}
	for _, document := range page.Notices {
		var notice renderNotice
		if err := decodeRenderDocument(document, &notice); err != nil {
			return nil, err
		}
		if notice.ID == "" || notice.Created.IsZero() || notice.Body.MessageID == "" || notice.Body.ChannelID == "" {
			return nil, errors.New("Teamup notice omitted its presentation identity, timestamp or body")
		}
		switch notice.Kind {
		case "delivery_closed":
			if notice.Body.RecipientID == "" || notice.Body.FullBytes < len(notice.Body.Excerpt) {
				return nil, errors.New("Teamup notice omitted its presentation identity, timestamp or body")
			}
			if notice.Body.Reason != "recipient_dismissed" && notice.Body.Reason != "channel_deleted" {
				return nil, errors.New("Teamup notice has an unsupported closing reason")
			}
		case "reply_requested":
			if notice.Body.Kind != notice.Kind || notice.Body.SenderID == "" || notice.Body.SenderLabel == "" || notice.Body.ReplyBy.IsZero() || notice.Body.TextBytes == nil || *notice.Body.TextBytes < len(notice.Body.Excerpt) {
				return nil, errors.New("Teamup notice omitted its presentation identity, timestamp or body")
			}
		case "reply_overdue":
			if notice.Body.Kind != notice.Kind || notice.Body.RecipientID == "" || notice.Body.RecipientLabel == "" || notice.Body.ReplyBy.IsZero() || notice.Body.TextBytes == nil || *notice.Body.TextBytes < len(notice.Body.Excerpt) || notice.Body.Reminded == nil || notice.Body.Paused == nil {
				return nil, errors.New("Teamup notice omitted its presentation identity, timestamp or body")
			}
			if (notice.Body.ReadState != "unread" && notice.Body.ReadState != "read") || (notice.Body.Presence != "online" && notice.Body.Presence != "offline") || !containsString([]string{"idle", "busy", "waiting", "unavailable", "unknown"}, notice.Body.ActivityStatus) {
				return nil, errors.New("Teamup reply overdue notice has invalid recipient state")
			}
		default:
			return nil, errors.New("Teamup notice has an unsupported kind")
		}
		entries = append(entries, renderedEntry{id: notice.ID, sequence: notice.Sequence, created: notice.Created.UTC(), notice: &notice})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].sequence < entries[j].sequence })
	seen := make(map[string]bool, len(entries))
	prior := after
	for _, entry := range entries {
		if entry.sequence <= prior || seen[entry.id] {
			return nil, errors.New("Teamup mailbox has duplicate or non-forward entries")
		}
		seen[entry.id], prior = true, entry.sequence
	}
	return entries, nil
}

func decodeRenderDocument(document map[string]any, target any) error {
	data, err := json.Marshal(document)
	if err != nil {
		return fmt.Errorf("encode Teamup presentation document: %w", err)
	}
	if err := json.Unmarshal(data, target); err != nil {
		return fmt.Errorf("decode Teamup presentation document: %w", err)
	}
	return nil
}

func renderMailboxPrefix(entries []renderedEntry, query MailboxRequest, p MailboxPresentation, full, more, oversized bool) (RenderedMailbox, error) {
	return renderMessagePrefix(entries, query, p, full, more, oversized, nil, nil, nil)
}

func renderMessagePrefix(entries []renderedEntry, query MailboxRequest, p MailboxPresentation, full, more, oversized bool, history *HistoryRequest, reactions reactionPlan, queue *questionQueue) (RenderedMailbox, error) {
	result := RenderedMailbox{NextAfterSequence: query.AfterSequence, HasMore: more, PresentedIDs: []string{}, Oversized: oversized, AllComplete: true}
	labels, ids := mailboxLabels(entries, p)
	var text strings.Builder
	if oversized {
		text.WriteString("[oversized result: exceeds max_tool_result_bytes; returned alone]\n")
	}
	if len(ids) > 0 {
		text.WriteString("Members: ")
		for index, id := range ids {
			if index > 0 {
				text.WriteString("; ")
			}
			// A human's status is shown where each label is defined.
			fmt.Fprintf(&text, "%s%s = %s", labels[id], humanStatusSuffix(p.Members, id), id)
		}
		text.WriteString("\n")
	}
	date, channel := "", ""
	for _, entry := range entries {
		if nextDate := entry.created.Format("2006-01-02"); nextDate != date {
			fmt.Fprintf(&text, "\n%s UTC\n", nextDate)
			date = nextDate
		}
		if entry.message != nil {
			message := entry.message
			if message.ChannelID != channel {
				if name := singleLine(p.ChannelNames[message.ChannelID]); name != "" {
					fmt.Fprintf(&text, "\n#%s %s\n", name, message.ChannelID)
				} else {
					fmt.Fprintf(&text, "\n#%s\n", message.ChannelID)
				}
				channel = message.ChannelID
			}
			fmt.Fprintf(&text, "[%s] %s %s", message.ID, entry.created.Format("15:04"), labels[message.SenderID])
			var recipients []string
			if containsString(message.RecipientIDs, p.SelfMemberID) {
				recipients = append(recipients, "you")
			}
			for _, id := range message.RecipientIDs {
				if id != p.SelfMemberID {
					recipients = append(recipients, labels[id])
				}
			}
			if len(recipients) != 1 || recipients[0] != "you" {
				fmt.Fprintf(&text, " → %s", strings.Join(recipients, ", "))
			}
			// The server owns the set of priorities: a value this build
			// doesn't know renders as given rather than failing the page.
			switch message.Priority {
			case "urgent":
				text.WriteString(" · PRIORITY")
			case "low":
				text.WriteString(" · LOW")
			case "normal", "":
			default:
				fmt.Fprintf(&text, " · priority %q", utf8Excerpt(singleLine(message.Priority), 64))
			}
			if message.ReplyID != "" {
				fmt.Fprintf(&text, " · re %s", message.ReplyID)
			}
			text.WriteString("\n")
			// Agents see each mention at its current name; excerpts and the
			// budget apply to that rendered text.
			whole, err := renderMentionText(message.Content.Text, message.Mentions, p)
			if err != nil {
				return RenderedMailbox{}, err
			}
			body := whole
			excerpt := false
			if !full && history != nil && history.Query != "" {
				body, err = renderSearchBody(message.SearchExcerpt, message.Mentions, p)
				if err != nil {
					return RenderedMailbox{}, err
				}
				excerpt = message.SearchExcerpt.CutBefore || message.SearchExcerpt.CutAfter
			} else if !full {
				body = utf8Excerpt(body, p.ExcerptBytes)
				excerpt = len(body) < len(whole)
			}
			text.WriteString(body)
			text.WriteString("\n")
			if !full && history == nil && queue == nil {
				if message.Complete == nil {
					return RenderedMailbox{}, errors.New("Teamup inbox message omitted complete state")
				}
				fmt.Fprintf(&text, "[complete: %t]\n", !excerpt)
			}
			if !excerpt && history == nil && queue == nil {
				result.Complete = append(result.Complete, ReadAheadItem{ID: message.ID, Sequence: entry.sequence, Urgent: message.Priority == "urgent"})
			}
			if excerpt {
				result.AllComplete = false
				fmt.Fprintf(&text, "[excerpt: true, %d bytes in full; read message %s]\n", len(whole), message.ID)
			}
			// The batch is part of the item, presented whole like its identity.
			writeRenderedQuestionBatch(&text, message, labels, p.SelfMemberID)
			writeRenderedAttachments(&text, message, p.AttachmentsDir)
			writeRenderedReactions(&text, message, reactions[message.ID], labels, p.Members)
			writeRenderedReadState(&text, message, labels)
		} else {
			notice := entry.notice
			if channel != "notices" {
				text.WriteString("\n# Notices\n")
				channel = "notices"
			}
			fmt.Fprintf(&text, "[%s] %s Notice · re %s\n", notice.ID, entry.created.Format("15:04"), notice.Body.MessageID)
			switch notice.Kind {
			case "delivery_closed":
				reason := "the recipient was dismissed"
				if notice.Body.Reason == "channel_deleted" {
					reason = "the channel was deleted"
				}
				fmt.Fprintf(&text, "Your message in #%s %s to %s was not acknowledged before %s.\n", singleLine(notice.Body.ChannelName), notice.Body.ChannelID, labels[notice.Body.RecipientID], reason)
			case "reply_requested":
				fmt.Fprintf(&text, "%s asked for a reply by %s.\n", labels[notice.Body.SenderID], noticeReplyTime(notice))
			case "reply_overdue":
				fmt.Fprintf(&text, "No reply from %s by %s. %s.\n", labels[notice.Body.RecipientID], noticeReplyTime(notice), replyOverdueState(notice))
			}
			text.WriteString(notice.Body.Excerpt)
			text.WriteString("\n")
			fullBytes := notice.Body.FullBytes
			if notice.Body.TextBytes != nil {
				fullBytes = *notice.Body.TextBytes
			}
			if len(notice.Body.Excerpt) < fullBytes {
				result.AllComplete = false
				fmt.Fprintf(&text, "[excerpt: true, %d bytes in full; original message %s]\n", fullBytes, notice.Body.MessageID)
			}
		}
		text.WriteString("\n")
		result.NextAfterSequence = entry.sequence
		result.PresentedIDs = append(result.PresentedIDs, entry.id)
	}
	if queue != nil {
		if err := queue.footer(&text, entries, more); err != nil {
			return RenderedMailbox{}, err
		}
	} else if len(entries) == 0 {
		if history != nil {
			text.WriteString("No messages in this history page.\n")
		} else {
			text.WriteString("No unread entries in this page.\n")
		}
	}
	if queue != nil {
		// The queue's continuation is written by its footer.
	} else if history != nil {
		if more && len(entries) > 0 {
			next := *history
			if history.AfterSequence != nil {
				value := entries[len(entries)-1].sequence
				next.AfterSequence = &value
				next.AtOrBeforeSequence = nil
			} else {
				value := entries[0].sequence - 1
				next.AtOrBeforeSequence = &value
				next.AfterSequence = nil
			}
			result.HistoryContinuation = &next
			encoded, err := encodeHistoryContinuation(next)
			if err != nil {
				return RenderedMailbox{}, err
			}
			fmt.Fprintf(&text, "More history: call history with %s.\n", encoded)
		}
		text.WriteString("History reads never acknowledge inbox entries.")
	} else if more {
		fmt.Fprintf(&text, "More unread: call inbox with after_sequence=%d", result.NextAfterSequence)
		if query.ChannelID != "" {
			fmt.Fprintf(&text, ", channel_id=%s", query.ChannelID)
		}
		text.WriteString(".\n")
	}
	if history == nil && queue == nil {
		text.WriteString("Acknowledge only the IDs you have handled.")
	}
	result.Text = text.String()
	var err error
	result.EncodedBytes, err = p.EncodedSize(result.Text)
	if err != nil {
		return RenderedMailbox{}, err
	}
	if result.EncodedBytes < 0 {
		return RenderedMailbox{}, errors.New("model output encoder returned a negative size")
	}
	return result, nil
}

func mailboxLabels(entries []renderedEntry, p MailboxPresentation) (map[string]string, []string) {
	names := make(map[string]string, len(p.Members))
	for _, member := range p.Members {
		names[member.ID] = singleLine(member.DisplayName)
	}
	used := map[string]bool{}
	for _, entry := range entries {
		if entry.message != nil {
			used[entry.message.SenderID] = true
			for _, id := range entry.message.RecipientIDs {
				used[id] = true
			}
			for _, state := range entry.message.ReadState {
				used[state.MemberID] = true
			}
		} else {
			id, label := entry.notice.Body.RecipientID, entry.notice.Body.RecipientLabel
			if entry.notice.Kind == "reply_requested" {
				id, label = entry.notice.Body.SenderID, entry.notice.Body.SenderLabel
			}
			used[id] = true
			if names[id] == "" {
				names[id] = singleLine(label)
			}
		}
	}
	ids := make([]string, 0, len(used))
	groups := map[string][]string{}
	for id := range used {
		ids = append(ids, id)
		if names[id] == "" {
			names[id] = id
		}
		groups[names[id]] = append(groups[names[id]], id)
	}
	sort.Strings(ids)
	labels := make(map[string]string, len(ids))
	for _, id := range ids {
		name := names[id]
		if len(groups[name]) > 1 || name == "you" {
			// Grow the suffix until it distinguishes every equal-name member.
			width := 8
			for width < len(id) && !uniqueSuffix(id, groups[name], width) {
				width++
			}
			if width > len(id) {
				width = len(id)
			}
			name += " [" + id[len(id)-width:] + "]"
		}
		labels[id] = name
	}
	// A natural display name can equal another member's generated short label.
	// In that rare case use full IDs for every suffix: canonical member IDs have
	// a fixed width, so the final suffix distinguishes them regardless of names.
	seenLabels := make(map[string]bool, len(ids))
	for _, id := range ids {
		if seenLabels[labels[id]] {
			for _, memberID := range ids {
				labels[memberID] = names[memberID] + " [" + memberID + "]"
			}
			break
		}
		seenLabels[labels[id]] = true
	}
	return labels, ids
}

func noticeReplyTime(notice *renderNotice) string {
	replyBy := notice.Body.ReplyBy.UTC()
	created := notice.Created.UTC()
	if replyBy.Year() == created.Year() && replyBy.YearDay() == created.YearDay() {
		return replyBy.Format("15:04")
	}
	return replyBy.Format("Jan 2, 15:04")
}

// landingTimeLabel reuses the mailbox's UTC display convention without
// introducing a clock dependency into the pure landing planner.
func landingTimeLabel(value, created string) string {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return singleLine(value)
	}
	start, err := time.Parse(time.RFC3339Nano, created)
	if err == nil && at.UTC().Year() == start.UTC().Year() && at.UTC().YearDay() == start.UTC().YearDay() {
		return at.UTC().Format("15:04")
	}
	return at.UTC().Format("Jan 2, 15:04")
}

func replyOverdueState(notice *renderNotice) string {
	body := notice.Body
	if body.Presence == "offline" {
		return "They're offline"
	}
	if *body.Paused {
		return "They're paused"
	}
	if body.ActivityStatus == "unavailable" {
		if body.ActivityReason != nil && singleLine(body.ActivityReason.Summary) != "" {
			return "They're unavailable: " + singleLine(body.ActivityReason.Summary)
		}
		return "They're unavailable"
	}
	if body.ReadState == "unread" {
		return "They haven't read it"
	}
	if body.ActivityStatus == "busy" || body.ActivityStatus == "waiting" {
		return "They read it and are still working"
	}
	if body.ActivityStatus == "idle" {
		return "They read it and stopped without replying"
	}
	return "Their state is unknown"
}

func uniqueSuffix(id string, group []string, width int) bool {
	suffix := id[len(id)-width:]
	for _, other := range group {
		if other != id && strings.HasSuffix(other, suffix) {
			return false
		}
	}
	return true
}

func writeRenderedReadState(text *strings.Builder, message *renderMessage, labels map[string]string) {
	if message.ReadState == nil {
		text.WriteString("[read state: not tracked]\n")
		return
	}
	var readers, seen, closed []string
	for _, state := range message.ReadState {
		switch state.State {
		case "unread":
			if state.SeenAt != nil {
				seen = append(seen, labels[state.MemberID])
			}
		case "acknowledged":
			readers = append(readers, labels[state.MemberID])
		case "closed":
			closed = append(closed, labels[state.MemberID]+" ("+state.Reason+")")
		}
	}
	if len(readers) > 0 {
		fmt.Fprintf(text, "Read: %s.\n", strings.Join(readers, ", "))
	}
	if len(seen) > 0 {
		fmt.Fprintf(text, "Seen: %s.\n", strings.Join(seen, ", "))
	}
	if len(closed) > 0 {
		fmt.Fprintf(text, "Closed: %s.\n", strings.Join(closed, ", "))
	}
}

// writeRenderedAttachments lists a message's files, one line each, with the
// absolute path the agent opens with its own file tools. A file name is the
// sender's display name only; the path is built from the attachment ID.
func writeRenderedAttachments(text *strings.Builder, message *renderMessage, dir string) {
	for _, item := range message.Attachments {
		if item.Removed {
			fmt.Fprintf(text, "[attachment %s · %s · removed by the owner]\n", item.ID, singleLine(item.FileName))
			continue
		}
		path := "path unavailable" // the project's directory was not found
		if dir != "" {
			path = filepath.Join(dir, item.ID)
		}
		fmt.Fprintf(text, "[attachment %s · %s · %s · %d bytes · %s]\n", item.ID, singleLine(item.FileName),
			item.MediaType, item.SizeBytes, path)
	}
}

// humanStatusSuffix marks a human who is not available: " (busy)" or
// " (away)". Agents and available humans have none.
func humanStatusSuffix(members []Member, id string) string {
	for _, member := range members {
		if member.ID == id && member.HumanStatus != nil && member.HumanStatus.State != "" && member.HumanStatus.State != "available" {
			return " (" + singleLine(member.HumanStatus.State) + ")"
		}
	}
	return ""
}

func singleLine(value string) string { return strings.Join(strings.Fields(value), " ") }

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func utf8Excerpt(text string, maximum int) string {
	if len(text) <= maximum {
		return text
	}
	end := maximum
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end]
}

// Keep the pure planner independent of the clock package while comparing
// RFC3339 instants correctly across differing fractional-second precision.
func landingSeenBefore(first, second string) bool {
	a, ea := time.Parse(time.RFC3339Nano, first)
	b, eb := time.Parse(time.RFC3339Nano, second)
	if ea != nil || eb != nil {
		return first < second
	}
	return a.Before(b)
}
