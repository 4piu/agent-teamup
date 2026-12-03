package chat

import (
	"time"

	"github.com/4piu/agent-teamup/internal/messagewire"
)

// Document is the same complete message projection returned by HTTP and
// measured by admission. A pre-cutover message keeps a null read_state.
func (value Message) Document() messagewire.Message {
	recipients := append([]string{}, value.RecipientIDs...)
	var reply *string
	if value.ReplyToMessageID != "" {
		reply = &value.ReplyToMessageID
	}
	var regarding *string
	if value.RegardingMessageID != "" {
		regarding = &value.RegardingMessageID
	}
	var source *messagewire.Source
	if value.Source != nil {
		converted := messagewire.Source(*value.Source)
		source = &converted
	}
	var states []messagewire.ReadState
	if value.ReadState != nil {
		states = make([]messagewire.ReadState, 0, len(value.ReadState))
		for _, state := range value.ReadState {
			entry := messagewire.ReadState{MemberID: state.MemberID, OwesReply: state.OwesReply, SeenAt: documentTime(state.SeenAt), RepliedAt: documentTime(state.RepliedAt)}
			if state.ReplyState != "" {
				value := state.ReplyState
				entry.ReplyState = &value
			}
			states = append(states, entry)
		}
	}
	var excerpt *messagewire.SearchExcerpt
	if value.SearchExcerpt != nil {
		excerpt = &messagewire.SearchExcerpt{Text: value.SearchExcerpt.Text, Ranges: value.SearchExcerpt.Ranges,
			TextStart: value.SearchExcerpt.TextStart, CutBefore: value.SearchExcerpt.CutBefore, CutAfter: value.SearchExcerpt.CutAfter}
	}
	var searchFiles *[]messagewire.SearchFile
	if value.SearchExcerpt != nil {
		files := make([]messagewire.SearchFile, 0, len(value.SearchFiles))
		for _, file := range value.SearchFiles {
			files = append(files, messagewire.SearchFile{AttachmentID: file.AttachmentID, Ranges: file.Ranges})
		}
		searchFiles = &files
	}
	attachments := make([]messagewire.Attachment, 0, len(value.Attachments))
	for _, item := range value.Attachments {
		attachments = append(attachments, messagewire.Attachment{ID: item.ID, FileName: item.FileName,
			MediaType: item.MediaType, SizeBytes: item.SizeBytes, SHA256: item.SHA256Hex(), Removed: item.Removed})
	}
	reactions := messagewire.Reactions{Sequence: value.Reactions.Sequence, MoreEmoji: value.Reactions.MoreEmoji,
		Items: make([]messagewire.ReactionSummary, 0, len(value.Reactions.Items))}
	for _, item := range value.Reactions.Items {
		reactions.Items = append(reactions.Items, item.Document())
	}
	if value.Reactions.NextCursor != "" {
		cursor := value.Reactions.NextCursor
		reactions.NextCursor = &cursor
	}
	var batch *messagewire.QuestionBatch
	if value.QuestionBatch != nil {
		batch = value.QuestionBatch.Document()
	}
	var answer *messagewire.QuestionBatchAnswer
	if value.QuestionBatchAnswer != nil {
		answer = value.QuestionBatchAnswer.Document()
	}
	return messagewire.Message{ID: value.ID, Attachments: attachments, Reactions: reactions, QuestionBatch: batch,
		QuestionBatchAnswer: answer,
		Mentions:            mentionDocuments(value.Mentions),
		AcceptedSequence:    value.AcceptedSequence, SearchExcerpt: excerpt, SearchFiles: searchFiles,
		SenderMemberID: value.SenderMemberID, SenderLabel: value.SenderLabel, ChannelID: value.ChannelID, RecipientMemberIDs: recipients,
		Content: messagewire.Content{Format: value.ContentFormat, Text: value.ContentText}, Priority: value.Priority, Complete: value.Complete,
		ReplyToMessageID: reply, RegardingMessageID: regarding, ReplyBy: documentTime(value.ReplyBy), SelectorProvenance: value.SelectorProvenance,
		CreatedAt: value.CreatedAt.UTC().Format(time.RFC3339Nano), Source: source, ReadState: states}
}

func documentTime(value *time.Time) *string {
	if value == nil {
		return nil
	}
	formatted := value.UTC().Format(time.RFC3339Nano)
	return &formatted
}

// Document is the wire form of one emoji summary.
func (value ReactionSummary) Document() messagewire.ReactionSummary {
	return messagewire.ReactionSummary{Emoji: value.Emoji, Count: value.Count, ReactedByCaller: value.ReactedByCaller,
		MemberIDs: append([]string{}, value.MemberIDs...), MoreMembers: value.MoreMembers}
}
