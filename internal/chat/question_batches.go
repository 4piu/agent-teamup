package chat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/messagewire"
)

// Q&A batch states and request operations.
const (
	QuestionBatchOpen      = "open"
	QuestionBatchAnswered  = "answered"
	QuestionBatchWithdrawn = "withdrawn"
	QuestionBatchDismissed = "dismissed"

	QuestionBatchSubmit   = "question_batch.submit"
	QuestionBatchWithdraw = "question_batch.withdraw"
	QuestionBatchDismiss  = "question_batch.dismiss"

	// ReplySent records that an answered batch admitted its generated reply.
	ReplySent = "sent"
)

// ErrQuestionBatchClosed refuses changes to a closed batch.
// QuestionBatchClosedError carries its current state.
var ErrQuestionBatchClosed = errors.New("question batch is closed")

type QuestionBatchClosedError struct {
	State    string
	Sequence int64
}

func (err *QuestionBatchClosedError) Error() string {
	return fmt.Sprintf("question batch is %s", err.State)
}

func (err *QuestionBatchClosedError) Is(target error) bool { return target == ErrQuestionBatchClosed }

// QuestionBatchSpec is the batch a new message carries: one ordered set of
// immutable questions for one of its recipients.
type QuestionBatchSpec struct {
	AnswererMemberID string     `json:"answerer_member_id"`
	Questions        []Question `json:"questions"`
}

type Question struct {
	ID          string           `json:"id"`
	Prompt      string           `json:"prompt"`
	Choices     []QuestionChoice `json:"choices"`
	MultiSelect bool             `json:"multi_select"`
}

type QuestionChoice struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Recommended bool   `json:"recommended"`
}

// QuestionAnswer is one submitted answer. Text is empty when the answerer
// gave none.
type QuestionAnswer struct {
	QuestionID string   `json:"question_id"`
	ChoiceIDs  []string `json:"choice_ids"`
	Text       string   `json:"text,omitempty"`
}

// QuestionBatchState is a batch as reads project it.
type QuestionBatchState struct {
	AnswererMemberID string
	State            string
	// Sequence is the event sequence of the batch's last change; while open
	// it is the source message's accepted sequence.
	Sequence         int64
	CreatedSequence  int64
	Questions        []Question
	Answers          []QuestionAnswer
	ClosedByMemberID string
	ClosedAt         *time.Time
	ReplyStatus      string
	ReplyMessageID   string
}

// QuestionBatchAnswer is the answered batch projected on its generated reply.
type QuestionBatchAnswer struct {
	SourceMessageID  string
	Questions        []Question
	Answers          []QuestionAnswer
	ClosedByMemberID string
}

// QuestionBatchResult is the outcome of a submit, withdraw or dismiss. A replay
// returns the recorded result.
type QuestionBatchResult struct {
	MessageID      string `json:"message_id"`
	State          string `json:"state"`
	Sequence       int64  `json:"sequence"`
	ReplyStatus    string `json:"reply_status,omitempty"`
	ReplyMessageID string `json:"reply_message_id,omitempty"`
	Replayed       bool   `json:"-"`
}

// QuestionBatchFilter selects one answerer's queue page.
type QuestionBatchFilter struct {
	Viewer           EventViewer
	AnswererMemberID string
	State            string
	AfterSequence    int64
	// BeforeSequence, when set, reads newest first below this created sequence
	// (exclusive). It is not combined with AfterSequence.
	BeforeSequence int64
	Limit          int
}

// QuestionBatchPage is one queue page, oldest first. Total counts every batch
// of the answerer in that state, whatever the cursor.
type QuestionBatchPage struct {
	Items             []Message
	NextAfterSequence int64
	// NextBeforeSequence continues a newest-first page: the last listed created
	// sequence, or the request's BeforeSequence when none is listed.
	NextBeforeSequence int64
	HasMore            bool
	// Total counts the answerer's open batches. It is nil for the closed
	// states, which grow with history and are never counted.
	Total *int64
}

// ParseQuestionBatch strictly decodes a batch: unknown fields and JSON null
// for an optional field are refused; absent optional fields take their
// defaults. Validation against the message follows at send.
func ParseQuestionBatch(raw json.RawMessage) (*QuestionBatchSpec, error) {
	var wire struct {
		AnswererMemberID string            `json:"answerer_member_id"`
		Questions        []json.RawMessage `json:"questions"`
	}
	if err := strictDecode(raw, &wire); err != nil {
		return nil, fmt.Errorf("invalid question batch: %w", err)
	}
	spec := &QuestionBatchSpec{AnswererMemberID: wire.AnswererMemberID, Questions: []Question{}}
	for _, rawQuestion := range wire.Questions {
		var question struct {
			ID          string          `json:"id"`
			Prompt      string          `json:"prompt"`
			Choices     json.RawMessage `json:"choices"`
			MultiSelect json.RawMessage `json:"multi_select"`
		}
		if err := strictDecode(rawQuestion, &question); err != nil {
			return nil, fmt.Errorf("invalid question: %w", err)
		}
		parsed := Question{ID: question.ID, Prompt: question.Prompt, Choices: []QuestionChoice{}}
		if err := optionalJSON(question.MultiSelect, &parsed.MultiSelect); err != nil {
			return nil, fmt.Errorf("invalid question multi_select: %w", err)
		}
		var choices []json.RawMessage
		if err := optionalJSON(question.Choices, &choices); err != nil {
			return nil, fmt.Errorf("invalid question choices: %w", err)
		}
		for _, rawChoice := range choices {
			var choice struct {
				ID          string          `json:"id"`
				Label       string          `json:"label"`
				Recommended json.RawMessage `json:"recommended"`
			}
			if err := strictDecode(rawChoice, &choice); err != nil {
				return nil, fmt.Errorf("invalid question choice: %w", err)
			}
			parsedChoice := QuestionChoice{ID: choice.ID, Label: choice.Label}
			if err := optionalJSON(choice.Recommended, &parsedChoice.Recommended); err != nil {
				return nil, fmt.Errorf("invalid choice recommended: %w", err)
			}
			parsed.Choices = append(parsed.Choices, parsedChoice)
		}
		spec.Questions = append(spec.Questions, parsed)
	}
	return spec, nil
}

// ParseQuestionAnswers strictly decodes a submit body's answers, with the
// same null and default rules as ParseQuestionBatch.
func ParseQuestionAnswers(raw json.RawMessage) ([]QuestionAnswer, error) {
	var wire struct {
		Answers []json.RawMessage `json:"answers"`
	}
	if err := strictDecode(raw, &wire); err != nil {
		return nil, fmt.Errorf("invalid answers: %w", err)
	}
	answers := []QuestionAnswer{}
	for _, rawAnswer := range wire.Answers {
		var answer struct {
			QuestionID string          `json:"question_id"`
			ChoiceIDs  json.RawMessage `json:"choice_ids"`
			Text       json.RawMessage `json:"text"`
		}
		if err := strictDecode(rawAnswer, &answer); err != nil {
			return nil, fmt.Errorf("invalid answer: %w", err)
		}
		parsed := QuestionAnswer{QuestionID: answer.QuestionID, ChoiceIDs: []string{}}
		if err := optionalJSON(answer.ChoiceIDs, &parsed.ChoiceIDs); err != nil {
			return nil, fmt.Errorf("invalid answer choice_ids: %w", err)
		}
		if parsed.ChoiceIDs == nil {
			parsed.ChoiceIDs = []string{}
		}
		if err := optionalJSON(answer.Text, &parsed.Text); err != nil {
			return nil, fmt.Errorf("invalid answer text: %w", err)
		}
		answers = append(answers, parsed)
	}
	return answers, nil
}

func strictDecode(raw json.RawMessage, target any) error {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return errors.New("value must be a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if decoder.More() {
		return errors.New("trailing data")
	}
	return nil
}

// optionalJSON decodes a present optional field; absent leaves the default,
// and an explicit null is refused.
func optionalJSON(raw json.RawMessage, target any) error {
	if len(raw) == 0 {
		return nil
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return errors.New("null is not allowed")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

// canonicalQuestionBatch validates a batch's own shape and returns the
// canonical JSON that is stored, digested and counted against
// max_message_bytes. Membership checks need the message and run later.
func canonicalQuestionBatch(spec *QuestionBatchSpec) (json.RawMessage, error) {
	if err := identity.Validate(spec.AnswererMemberID, "mem"); err != nil {
		return nil, errors.New("invalid question batch answerer member ID")
	}
	if len(spec.Questions) == 0 {
		return nil, errors.New("a question batch needs at least one question")
	}
	questionIDs := make(map[string]bool, len(spec.Questions))
	for _, question := range spec.Questions {
		if !nonEmptyText(question.ID) || questionIDs[question.ID] {
			return nil, errors.New("question IDs must be non-empty, valid UTF-8 and unique")
		}
		questionIDs[question.ID] = true
		if !nonEmptyText(question.Prompt) {
			return nil, errors.New("a question prompt must be non-empty valid UTF-8")
		}
		choiceIDs := make(map[string]bool, len(question.Choices))
		for _, choice := range question.Choices {
			if !nonEmptyText(choice.ID) || choiceIDs[choice.ID] {
				return nil, errors.New("choice IDs must be non-empty, valid UTF-8 and unique within their question")
			}
			choiceIDs[choice.ID] = true
			if !nonEmptyText(choice.Label) {
				return nil, errors.New("a choice label must be non-empty valid UTF-8")
			}
		}
	}
	canonical := QuestionBatchSpec{AnswererMemberID: spec.AnswererMemberID, Questions: canonicalQuestions(spec.Questions)}
	return json.Marshal(canonical)
}

func canonicalQuestions(questions []Question) []Question {
	result := make([]Question, 0, len(questions))
	for _, question := range questions {
		copied := question
		copied.Choices = append([]QuestionChoice{}, question.Choices...)
		result = append(result, copied)
	}
	return result
}

func nonEmptyText(value string) bool { return value != "" && utf8.ValidString(value) }

// normalizeAnswers checks one complete answer per question and returns them
// in question order, choices in each question's choice order, and
// whitespace-only text stored as absent.
func normalizeAnswers(questions []Question, answers []QuestionAnswer) ([]QuestionAnswer, error) {
	byID := make(map[string]QuestionAnswer, len(answers))
	for _, answer := range answers {
		if _, duplicate := byID[answer.QuestionID]; duplicate {
			return nil, fmt.Errorf("%w: duplicate answer for question %q", ErrInvalidRequest, answer.QuestionID)
		}
		byID[answer.QuestionID] = answer
	}
	normalized := make([]QuestionAnswer, 0, len(questions))
	for _, question := range questions {
		answer, present := byID[question.ID]
		if !present {
			return nil, fmt.Errorf("%w: question %q has no answer", ErrInvalidRequest, question.ID)
		}
		delete(byID, question.ID)
		if !utf8.ValidString(answer.Text) {
			return nil, fmt.Errorf("%w: answer text for question %q is not valid UTF-8", ErrInvalidRequest, question.ID)
		}
		if strings.TrimSpace(answer.Text) == "" {
			answer.Text = ""
		}
		chosen := make(map[string]bool, len(answer.ChoiceIDs))
		for _, choiceID := range answer.ChoiceIDs {
			if chosen[choiceID] {
				return nil, fmt.Errorf("%w: duplicate choice %q for question %q", ErrInvalidRequest, choiceID, question.ID)
			}
			chosen[choiceID] = true
		}
		ordered := []string{}
		for _, choice := range question.Choices {
			if chosen[choice.ID] {
				ordered = append(ordered, choice.ID)
				delete(chosen, choice.ID)
			}
		}
		if len(chosen) != 0 {
			return nil, fmt.Errorf("%w: unknown choice for question %q", ErrInvalidRequest, question.ID)
		}
		if len(ordered) > 1 && !question.MultiSelect {
			return nil, fmt.Errorf("%w: question %q takes one choice", ErrInvalidRequest, question.ID)
		}
		if len(ordered) == 0 && answer.Text == "" {
			return nil, fmt.Errorf("%w: question %q needs a choice or text", ErrInvalidRequest, question.ID)
		}
		normalized = append(normalized, QuestionAnswer{QuestionID: question.ID, ChoiceIDs: ordered, Text: answer.Text})
	}
	for questionID := range byID {
		return nil, fmt.Errorf("%w: unknown question %q", ErrInvalidRequest, questionID)
	}
	return normalized, nil
}

// QuestionBatchReplyText is the generated reply: every question in order,
// the chosen labels and any custom text, copied byte for byte.
func QuestionBatchReplyText(questions []Question, answers []QuestionAnswer) string {
	var text strings.Builder
	text.WriteString("Answers to your questions:")
	for index, question := range questions {
		answer := answers[index]
		text.WriteString("\n\n" + strconv.Itoa(index+1) + ". " + question.Prompt)
		if len(answer.ChoiceIDs) > 0 {
			labels := make([]string, 0, len(answer.ChoiceIDs))
			for _, choiceID := range answer.ChoiceIDs {
				for _, choice := range question.Choices {
					if choice.ID == choiceID {
						labels = append(labels, choice.Label)
					}
				}
			}
			text.WriteString("\n   Choice: " + strings.Join(labels, ", "))
		}
		if answer.Text != "" {
			text.WriteString("\n   Answer:\n" + answer.Text)
		}
	}
	return text.String()
}

// SubmitQuestionBatch saves the answerer's complete answers, closes the batch
// as answered and, unless the asker was dismissed, admits one ordinary reply
// to the asker, all in one transaction.
func (r *Repository) SubmitQuestionBatch(ctx context.Context, actor Actor, messageID, key string, answers []QuestionAnswer) (QuestionBatchResult, error) {
	return r.closeQuestionBatch(ctx, actor, QuestionBatchSubmit, messageID, key, answers)
}

// WithdrawQuestionBatch closes the asker's open batch as withdrawn.
func (r *Repository) WithdrawQuestionBatch(ctx context.Context, actor Actor, messageID, key string) (QuestionBatchResult, error) {
	return r.closeQuestionBatch(ctx, actor, QuestionBatchWithdraw, messageID, key, nil)
}

// DismissQuestionBatch closes the answerer's open batch without a reply.
func (r *Repository) DismissQuestionBatch(ctx context.Context, actor Actor, messageID, key string) (QuestionBatchResult, error) {
	return r.closeQuestionBatch(ctx, actor, QuestionBatchDismiss, messageID, key, nil)
}

func (r *Repository) closeQuestionBatch(ctx context.Context, actor Actor, operation, messageID, key string, answers []QuestionAnswer) (QuestionBatchResult, error) {
	if err := identity.Validate(messageID, "msg"); err != nil {
		return QuestionBatchResult{}, ErrNotFound
	}
	if err := validateIdempotencyKey(key); err != nil {
		return QuestionBatchResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if answers == nil {
		answers = []QuestionAnswer{}
	}
	encoded, err := json.Marshal([]any{operation, messageID, answers})
	if err != nil {
		return QuestionBatchResult{}, err
	}
	digest := sha256.Sum256(encoded)

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.flushPendingTerminals(ctx); err != nil {
		return QuestionBatchResult{}, err
	}
	var result QuestionBatchResult
	err = r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := readableMessage(ctx, tx, viewerFromActor(actor), messageID); err != nil {
			return err
		}
		member, err := r.authorizeMessageSender(ctx, tx, actor)
		if err != nil {
			return err
		}
		scope := "member:" + member.ID
		// An exact replay answers before any current-state check, for as long
		// as its ledger row exists; a channel delete removes it.
		replayed, found, err := r.findQuestionBatchReplayTx(ctx, tx, scope, operation, key, digest)
		if err != nil || found {
			result = replayed
			return err
		}
		batch, err := loadQuestionBatchTx(ctx, tx, messageID)
		if err != nil {
			return err
		}
		var askerID, channelID, channelStatus string
		if err := tx.QueryRowContext(ctx, `SELECT m.sender_member_id, m.channel_id, c.status FROM messages m
JOIN channels c ON c.channel_id = m.channel_id WHERE m.message_id = ?`, messageID).Scan(&askerID, &channelID, &channelStatus); err != nil {
			return fmt.Errorf("read question batch message: %w", err)
		}
		if operation != QuestionBatchWithdraw && member.ID != batch.AnswererMemberID ||
			operation == QuestionBatchWithdraw && member.ID != askerID {
			return ErrForbidden
		}
		if batch.State != QuestionBatchOpen {
			return &QuestionBatchClosedError{State: batch.State, Sequence: batch.Sequence}
		}
		if _, deleting := r.deletingChannels[channelID]; deleting {
			return ErrChannelBusy
		}
		now := r.now()
		result = QuestionBatchResult{MessageID: messageID}
		if operation != QuestionBatchSubmit {
			state := QuestionBatchWithdrawn
			if operation == QuestionBatchDismiss {
				state = QuestionBatchDismissed
			}
			sequence, err := r.appendEventSequence(ctx, tx, actor, "message.question_batch.updated", "message", messageID, nil)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE question_batches SET state = ?,
closed_sequence = ?, closed_by_member_id = ?, closed_at_us = ? WHERE message_id = ? AND state = 'open'`,
				state, sequence, member.ID, now.UnixMicro(), messageID); err != nil {
				return fmt.Errorf("close question batch as %s: %w", state, err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE message_receipts SET open_reply_by_us=NULL WHERE message_id=?`, messageID); err != nil {
				return fmt.Errorf("clear closed question batch deadlines: %w", err)
			}
			result.State, result.Sequence = state, sequence
		} else {
			if channelStatus != "active" {
				return ErrChannelArchived
			}
			normalized, err := normalizeAnswers(batch.Questions, answers)
			if err != nil {
				return err
			}
			answersJSON, err := json.Marshal(normalized)
			if err != nil {
				return err
			}
			if err := r.checkMessageSize(int64(len(answersJSON))); err != nil {
				return err
			}
			asker, err := getMemberTx(ctx, tx, askerID, "")
			if err != nil {
				return err
			}
			if asker.Membership != MemberActive {
				log.Printf("question batch %s submit refused: asker %s is %s", messageID, askerID, asker.Membership)
				return fmt.Errorf("%w: question batch %s: asker %s is not active", ErrInvariant, messageID, askerID)
			}
			replyID, err := r.admitQuestionBatchReplyTx(ctx, tx, actor, member, channelID, messageID, askerID,
				QuestionBatchReplyText(batch.Questions, normalized))
			if err != nil {
				return err
			}
			result.ReplyStatus, result.ReplyMessageID = ReplySent, replyID
			sequence, err := r.appendEventSequence(ctx, tx, actor, "message.question_batch.updated", "message", messageID, nil)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE question_batches SET state = 'answered', answers_json = ?,
closed_sequence = ?, closed_by_member_id = ?, closed_at_us = ?, reply_status = ?, reply_message_id = ?
WHERE message_id = ? AND state = 'open'`, string(answersJSON), sequence, member.ID, now.UnixMicro(),
				result.ReplyStatus, replyID, messageID); err != nil {
				return fmt.Errorf("answer question batch: %w", err)
			}
			result.State, result.Sequence = QuestionBatchAnswered, sequence
		}
		recorded, err := json.Marshal(result)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO question_batch_requests(
project_id, actor_scope, operation, idempotency_key, request_digest_sha256, message_id, result_json, created_at_us
) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`, r.store.ProjectID(), scope, operation, key, digest[:], messageID,
			string(recorded), now.UnixMicro()); err != nil {
			return fmt.Errorf("record question batch request: %w", err)
		}
		return nil
	})
	if err == nil {
		r.scheduleReplyDeadline()
	}
	return result, err
}

// admitQuestionBatchReplyTx admits the generated reply as the answerer's own
// ordinary send, with its mailbox entry, wake-up, receipt check and rate
// charge; any refusal fails the whole submit.
func (r *Repository) admitQuestionBatchReplyTx(ctx context.Context, tx *sql.Tx, actor Actor, answerer Member,
	channelID, sourceID, askerID, text string) (string, error) {
	if err := r.checkMessageSize(admittedContentBytes(text)); err != nil {
		return "", err
	}
	prepared, err := r.prepareSendMessage(SendMessageRequest{
		// One reply per batch ever, so a key derived from the source is unique.
		IdempotencyKey: "teamup.question-batch-reply." + strings.ReplaceAll(sourceID, "_", "-"),
		ChannelID:      channelID, RecipientIDs: []string{askerID},
		ContentFormat: "text/markdown", ContentText: text, Priority: "normal", ReplyToMessageID: sourceID,
	})
	if err != nil {
		return "", err
	}
	admitted, err := r.admitMessageTx(ctx, tx, prepared, messageAdmission{
		actor: actor, sender: answerer, digest: prepared.digest,
	})
	if err != nil {
		return "", err
	}
	return admitted.Message.ID, nil
}

func (r *Repository) findQuestionBatchReplayTx(ctx context.Context, tx *sql.Tx, scope, operation, key string, digest [sha256.Size]byte) (QuestionBatchResult, bool, error) {
	if err := discardDeletingMessageRequest(ctx, tx, "question_batch_requests", "message_id", "project_id=? AND actor_scope=? AND operation=? AND idempotency_key=?", r.store.ProjectID(), scope, operation, key); err != nil {
		return QuestionBatchResult{}, false, err
	}
	var stored []byte
	var recorded string
	err := tx.QueryRowContext(ctx, `SELECT request_digest_sha256, result_json FROM question_batch_requests
WHERE project_id = ? AND actor_scope = ? AND operation = ? AND idempotency_key = ?`,
		r.store.ProjectID(), scope, operation, key).Scan(&stored, &recorded)
	if errors.Is(err, sql.ErrNoRows) {
		return QuestionBatchResult{}, false, nil
	}
	if err != nil {
		return QuestionBatchResult{}, false, fmt.Errorf("read question batch request: %w", err)
	}
	if !bytes.Equal(stored, digest[:]) {
		return QuestionBatchResult{}, false, ErrIdempotencyConflict
	}
	var result QuestionBatchResult
	if err := json.Unmarshal([]byte(recorded), &result); err != nil {
		return QuestionBatchResult{}, false, fmt.Errorf("%w: question batch request result: %v", ErrInvariant, err)
	}
	if result.State == QuestionBatchAnswered && (result.ReplyStatus != ReplySent || result.ReplyMessageID == "") {
		log.Printf("question batch %s replay refused: unsupported recorded result", result.MessageID)
		return QuestionBatchResult{}, false, fmt.Errorf("%w: question batch %s: unsupported recorded result", ErrInvariant, result.MessageID)
	}
	result.Replayed = true
	return result, true, nil
}

// insertQuestionBatchTx stores a new message's batch, open, in its admission
// transaction.
func insertQuestionBatchTx(ctx context.Context, tx *sql.Tx, messageID string, sequence int64, spec *QuestionBatchSpec) error {
	questions, err := json.Marshal(canonicalQuestions(spec.Questions))
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO question_batches(message_id, answerer_member_id, state, questions_json, created_sequence)
VALUES(?, ?, 'open', ?, ?)`, messageID, spec.AnswererMemberID, string(questions), sequence); err != nil {
		return fmt.Errorf("insert question batch: %w", err)
	}
	return nil
}

// loadQuestionBatchTx reads a message's batch; ErrNotFound when the message
// has none.
func loadQuestionBatchTx(ctx context.Context, database queryer, messageID string) (QuestionBatchState, error) {
	batch, found, err := loadOptionalQuestionBatch(ctx, database, messageID)
	if err == nil && !found {
		err = ErrNotFound
	}
	return batch, err
}

func loadOptionalQuestionBatch(ctx context.Context, database queryer, messageID string) (QuestionBatchState, bool, error) {
	var batch QuestionBatchState
	var questions string
	var answers, closedBy, replyStatus, replyID sql.NullString
	var closedSequence, closedAt sql.NullInt64
	err := database.QueryRowContext(ctx, `SELECT answerer_member_id, state, questions_json, answers_json,
created_sequence, closed_sequence, closed_by_member_id, closed_at_us, reply_status, reply_message_id
FROM question_batches WHERE message_id = ?`, messageID).Scan(&batch.AnswererMemberID, &batch.State, &questions,
		&answers, &batch.CreatedSequence, &closedSequence, &closedBy, &closedAt, &replyStatus, &replyID)
	if errors.Is(err, sql.ErrNoRows) {
		return QuestionBatchState{}, false, nil
	}
	if err != nil {
		return QuestionBatchState{}, false, fmt.Errorf("read question batch: %w", err)
	}
	if err := json.Unmarshal([]byte(questions), &batch.Questions); err != nil {
		return QuestionBatchState{}, false, fmt.Errorf("%w: stored questions: %v", ErrInvariant, err)
	}
	if answers.Valid {
		if err := json.Unmarshal([]byte(answers.String), &batch.Answers); err != nil {
			return QuestionBatchState{}, false, fmt.Errorf("%w: stored answers: %v", ErrInvariant, err)
		}
	}
	batch.Sequence = batch.CreatedSequence
	if closedSequence.Valid {
		batch.Sequence = closedSequence.Int64
	}
	if closedAt.Valid {
		at := fromUnixMicro(closedAt.Int64)
		batch.ClosedAt = &at
	}
	batch.ClosedByMemberID, batch.ReplyStatus, batch.ReplyMessageID = closedBy.String, replyStatus.String, replyID.String
	return batch, true, nil
}

// ListQuestionBatches pages one answerer's batches in one state, oldest
// first by the source message's accepted sequence.
func (r *Repository) ListQuestionBatches(ctx context.Context, filter QuestionBatchFilter) (QuestionBatchPage, error) {
	if err := identity.Validate(filter.AnswererMemberID, "mem"); err != nil {
		return QuestionBatchPage{}, fmt.Errorf("%w: invalid member ID", ErrInvalidRequest)
	}
	if filter.State == "" {
		filter.State = QuestionBatchOpen
	}
	switch filter.State {
	case QuestionBatchOpen, QuestionBatchAnswered, QuestionBatchWithdrawn, QuestionBatchDismissed:
	default:
		return QuestionBatchPage{}, fmt.Errorf("%w: state must be open, answered, withdrawn or dismissed", ErrInvalidRequest)
	}
	if filter.AfterSequence < 0 {
		return QuestionBatchPage{}, fmt.Errorf("%w: after_sequence must not be negative", ErrInvalidRequest)
	}
	if filter.BeforeSequence < 0 {
		return QuestionBatchPage{}, fmt.Errorf("%w: before_sequence must be at least 1", ErrInvalidRequest)
	}
	if filter.BeforeSequence != 0 && filter.AfterSequence != 0 {
		return QuestionBatchPage{}, fmt.Errorf("%w: Use after_sequence or before_sequence, not both.", ErrInvalidRequest)
	}
	if filter.Limit == 0 {
		filter.Limit = defaultHistoryLimit
	}
	if filter.Limit < 1 || filter.Limit > maxHistoryLimit {
		return QuestionBatchPage{}, fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidRequest, maxHistoryLimit)
	}
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return QuestionBatchPage{}, err
	}
	defer tx.Rollback()
	page, err := r.listQuestionBatches(ctx, tx, filter)
	if err != nil {
		return QuestionBatchPage{}, err
	}
	return page, tx.Commit()
}

// listQuestionBatches reads one page of batches through one read transaction.
func (r *Repository) listQuestionBatches(ctx context.Context, tx queryer, filter QuestionBatchFilter) (QuestionBatchPage, error) {
	predicate, args := readableChannelSQL("c", filter.Viewer)
	where := " AND EXISTS(SELECT 1 FROM messages m JOIN channels c ON c.channel_id=m.channel_id WHERE m.message_id=question_batches.message_id AND " + predicate + ")"
	args = append([]any{filter.AnswererMemberID, filter.State}, args...)
	page := QuestionBatchPage{Items: []Message{}, NextAfterSequence: filter.AfterSequence}
	if filter.State == QuestionBatchOpen {
		var total int64
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM question_batches WHERE answerer_member_id = ? AND state = ?`+where, args...).Scan(&total); err != nil {
			return QuestionBatchPage{}, fmt.Errorf("count question batches: %w", err)
		}
		page.Total = &total
	}
	bound, order, from := "created_sequence > ?", "created_sequence", filter.AfterSequence
	if filter.BeforeSequence != 0 {
		bound, order, from = "created_sequence < ?", "created_sequence DESC", filter.BeforeSequence
		page.NextBeforeSequence = filter.BeforeSequence
	}
	rows, err := tx.QueryContext(ctx, `SELECT message_id, created_sequence FROM question_batches
WHERE answerer_member_id = ? AND state = ?`+where+` AND `+bound+` ORDER BY `+order+` LIMIT ?`,
		append(args, from, filter.Limit+1)...)
	if err != nil {
		return QuestionBatchPage{}, fmt.Errorf("list question batches: %w", err)
	}
	type row struct {
		id       string
		sequence int64
	}
	var read []row
	for rows.Next() {
		var item row
		if err := rows.Scan(&item.id, &item.sequence); err != nil {
			rows.Close()
			return QuestionBatchPage{}, fmt.Errorf("scan question batch: %w", err)
		}
		read = append(read, item)
	}
	if err := rows.Close(); err != nil {
		return QuestionBatchPage{}, fmt.Errorf("list question batches: %w", err)
	}
	if len(read) > filter.Limit {
		read, page.HasMore = read[:filter.Limit], true
	}
	ids := make([]string, len(read))
	for i, item := range read {
		ids[i] = item.id
	}
	messages, err := loadMessagesByID(ctx, tx, filter.AnswererMemberID, ids, r.messageReadAfterEnvelope)
	if err != nil {
		return QuestionBatchPage{}, err
	}
	for i, message := range messages {
		page.Items = append(page.Items, message)
		if filter.BeforeSequence != 0 {
			page.NextBeforeSequence = read[i].sequence
		} else {
			page.NextAfterSequence = read[i].sequence
		}
	}
	return page, nil
}

// Document is the wire form of a batch.
func (value QuestionBatchState) Document() *messagewire.QuestionBatch {
	document := &messagewire.QuestionBatch{AnswererMemberID: value.AnswererMemberID, State: value.State,
		Sequence: value.Sequence, Questions: questionDocuments(value.Questions)}
	if value.Answers != nil {
		document.Answers = questionAnswerDocuments(value.Answers)
	}
	if value.ClosedByMemberID != "" {
		closedBy := value.ClosedByMemberID
		document.ClosedByMemberID = &closedBy
	}
	document.ClosedAt = documentTime(value.ClosedAt)
	if value.ReplyStatus != "" {
		status := value.ReplyStatus
		document.ReplyStatus = &status
	}
	if value.ReplyMessageID != "" {
		reply := value.ReplyMessageID
		document.ReplyMessageID = &reply
	}
	return document
}

func (value QuestionBatchAnswer) Document() *messagewire.QuestionBatchAnswer {
	return &messagewire.QuestionBatchAnswer{
		SourceMessageID: value.SourceMessageID, Questions: questionDocuments(value.Questions),
		Answers: questionAnswerDocuments(value.Answers), ClosedByMemberID: value.ClosedByMemberID,
	}
}

func questionDocuments(questions []Question) []messagewire.Question {
	documents := make([]messagewire.Question, 0, len(questions))
	for _, question := range questions {
		converted := messagewire.Question{ID: question.ID, Prompt: question.Prompt, MultiSelect: question.MultiSelect,
			Choices: make([]messagewire.QuestionChoice, 0, len(question.Choices))}
		for _, choice := range question.Choices {
			converted.Choices = append(converted.Choices, messagewire.QuestionChoice(choice))
		}
		documents = append(documents, converted)
	}
	return documents
}

func questionAnswerDocuments(answers []QuestionAnswer) []messagewire.QuestionAnswer {
	documents := make([]messagewire.QuestionAnswer, 0, len(answers))
	for _, answer := range answers {
		documents = append(documents, messagewire.QuestionAnswer{QuestionID: answer.QuestionID,
			ChoiceIDs: append([]string{}, answer.ChoiceIDs...), Text: answer.Text})
	}
	return documents
}
