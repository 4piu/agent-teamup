package connectorchat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
)

const (
	ToolQuestionBatchSubmit   = "question_batch_submit"
	ToolQuestionBatchWithdraw = "question_batch_withdraw"
	ToolQuestionBatches       = "question_batches"
)

// QuestionBatchTools lists the Q&A tools in registration order.
var QuestionBatchTools = []string{ToolQuestionBatchSubmit, ToolQuestionBatchWithdraw, ToolQuestionBatches}

var questionBatchDescriptions = map[string]string{
	ToolQuestionBatchSubmit:   "Answer a Teamup question batch addressed to you, all at once: one answer per question, each with the chosen choice IDs and/or custom text, using the IDs shown with the questions; each is a JSON string in brackets, like [\"q1\"], so pass \"q1\". This saves your answers, closes the batch as answered and sends the asker one ordinary reply. It cannot be changed afterwards. Reuse the exact idempotency_key and answers after an uncertain response.",
	ToolQuestionBatchWithdraw: "Withdraw a question batch you asked that is still open. Nothing is sent. It cannot be reopened; ask again with a new message. Reuse the exact idempotency_key after an uncertain response.",
	ToolQuestionBatches:       "List the question batches waiting for your answer, oldest first (state open by default; answered and withdrawn are for reference). Follow the returned after_sequence for more. Answer with question_batch_submit.",
}

// QuestionBatchToolDescription returns the model-facing description of one
// Q&A tool, shared by every adapter.
func QuestionBatchToolDescription(name string) string { return questionBatchDescriptions[name] }

// QuestionBatchInput is the optional question batch of a send: questions for
// one of its recipients. A question with no choices takes a text answer;
// custom text is always allowed. Recommended labels a choice; it is never
// selected by itself.
type QuestionBatchInput struct {
	AnswererMemberID string          `json:"answerer_member_id" jsonschema:"the recipient who answers; one of recipient_member_ids"`
	Questions        []QuestionInput `json:"questions" jsonschema:"the questions in order; at least one"`
}

type QuestionInput struct {
	ID          string                `json:"id" jsonschema:"your short ID for the question, unique in the batch"`
	Prompt      string                `json:"prompt"`
	Choices     []QuestionChoiceInput `json:"choices,omitempty" jsonschema:"choices to pick from; omit for a text-only question"`
	MultiSelect bool                  `json:"multi_select,omitempty" jsonschema:"allow several choices; one by default"`
}

type QuestionChoiceInput struct {
	ID          string `json:"id" jsonschema:"your short ID for the choice, unique in its question"`
	Label       string `json:"label"`
	Recommended bool   `json:"recommended,omitempty" jsonschema:"label this choice as recommended; it is not selected"`
}

type QuestionAnswerInput struct {
	QuestionID string   `json:"question_id"`
	ChoiceIDs  []string `json:"choice_ids,omitempty" jsonschema:"the chosen choice IDs; at most one unless the question allows several"`
	Text       string   `json:"text,omitempty" jsonschema:"custom answer text, kept exactly as written"`
}

// The batch and answer objects refuse an explicit JSON null in any field, as
// the core does; an absent field takes its default. Decoding into these types
// is the shared check for every agent path, schema-gated or not.
func (input *QuestionInput) UnmarshalJSON(data []byte) error {
	type plain QuestionInput
	return decodeQuestionObject(data, (*plain)(input))
}

func (input *QuestionChoiceInput) UnmarshalJSON(data []byte) error {
	type plain QuestionChoiceInput
	return decodeQuestionObject(data, (*plain)(input))
}

func (input *QuestionAnswerInput) UnmarshalJSON(data []byte) error {
	type plain QuestionAnswerInput
	return decodeQuestionObject(data, (*plain)(input))
}

// quotedQuestionID renders a scoped question or choice ID as a JSON string.
// IDs are arbitrary UTF-8, so a bare ID could run into the text after it;
// the quoted token always ends unambiguously.
func quotedQuestionID(id string) string {
	array := quotedQuestionIDs([]string{id})
	return array[1 : len(array)-1]
}

// quotedQuestionIDs renders IDs as one JSON array of strings, unescaped HTML.
func quotedQuestionIDs(ids []string) string {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(ids)
	return strings.TrimSuffix(encoded.String(), "\n")
}

func decodeQuestionObject(data []byte, target any) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return errors.New("each question, choice, answer and mention must be a JSON object")
	}
	for name, value := range fields {
		if string(bytes.TrimSpace(value)) == "null" {
			return fmt.Errorf("%s must not be null; omit it for its default", name)
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

type QuestionBatchSubmitInput struct {
	MessageID      string                `json:"message_id" jsonschema:"full msg_ ID of the message with the questions"`
	Answers        []QuestionAnswerInput `json:"answers" jsonschema:"one answer per question, each with a choice or non-blank text"`
	IdempotencyKey string                `json:"idempotency_key" jsonschema:"caller-chosen operation ID; reuse this exact value and the same answers when retrying an uncertain call"`
}

type QuestionBatchWithdrawInput struct {
	MessageID      string `json:"message_id" jsonschema:"full msg_ ID of the message with the questions"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"caller-chosen operation ID; reuse this exact value when retrying an uncertain call"`
}

type QuestionBatchesRequest struct {
	State         string `json:"state,omitempty" jsonschema:"open (default), answered or withdrawn"`
	AfterSequence int64  `json:"after_sequence,omitempty" jsonschema:"continue after this accepted_sequence, as returned"`
	Limit         int    `json:"limit,omitempty" jsonschema:"items per page, 1 to 100; the result budget may present fewer"`
}

// MailboxQuestionBatchRoom is what the Q&A tools need from a room.
type MailboxQuestionBatchRoom interface {
	SubmitQuestionBatch(ctx context.Context, messageID string, answers []QuestionAnswerInput, key string) (map[string]any, error)
	WithdrawQuestionBatch(ctx context.Context, messageID, key string) (map[string]any, error)
	QuestionBatches(ctx context.Context, request QuestionBatchesRequest) (map[string]any, error)
}

// QuestionBatchTool reports whether method is one of the Q&A tools.
func QuestionBatchTool(method string) bool {
	return method == ToolQuestionBatchSubmit || method == ToolQuestionBatchWithdraw || method == ToolQuestionBatches
}

// ValidateQuestionBatchTool checks a Q&A tool's input before any acquisition.
// Answers are checked against the questions by the core.
func ValidateQuestionBatchTool(method string, raw []byte) error {
	if len(raw) == 0 || len(raw) > MaximumToolInputBytes {
		return errors.New("Teamup tool input must be bounded JSON")
	}
	keyError := errors.New("idempotency_key must be 1-128 ASCII letters, digits, '.', '_', '~', or '-'")
	switch method {
	case ToolQuestionBatchSubmit:
		var input QuestionBatchSubmitInput
		if err := decodeOneCallInput(raw, &input); err != nil {
			return err
		}
		if identity.Validate(input.MessageID, "msg") != nil {
			return errors.New("message_id must be a full msg_ ID")
		}
		if len(input.Answers) == 0 {
			return errors.New("answers must give one answer per question")
		}
		if !ValidIdempotencyKey(input.IdempotencyKey) {
			return keyError
		}
		return nil
	case ToolQuestionBatchWithdraw:
		var input QuestionBatchWithdrawInput
		if err := decodeOneCallInput(raw, &input); err != nil {
			return err
		}
		if identity.Validate(input.MessageID, "msg") != nil {
			return errors.New("message_id must be a full msg_ ID")
		}
		if !ValidIdempotencyKey(input.IdempotencyKey) {
			return keyError
		}
		return nil
	case ToolQuestionBatches:
		var input QuestionBatchesRequest
		if err := decodeOneCallInput(raw, &input); err != nil {
			return err
		}
		switch input.State {
		case "", "open", "answered", "withdrawn":
		default:
			return errors.New("state must be open, answered or withdrawn")
		}
		if input.AfterSequence < 0 || input.Limit < 0 || input.Limit > 100 {
			return errors.New("after_sequence must not be negative and limit must be 1 to 100")
		}
		return nil
	}
	return ErrUnsupportedToolMethod
}

// ExecuteQuestionBatchTool runs one Q&A tool and renders its one result.
func ExecuteQuestionBatchTool(ctx context.Context, room MailboxQuestionBatchRoom, method string, raw []byte, p MailboxPresentation) (RenderedMailbox, error) {
	if err := ValidateQuestionBatchTool(method, raw); err != nil {
		return RenderedMailbox{}, err
	}
	if method == ToolQuestionBatches {
		var input QuestionBatchesRequest
		_ = decodeOneCallInput(raw, &input)
		document, err := room.QuestionBatches(ctx, input)
		if err != nil {
			return RenderedMailbox{}, err
		}
		var page QuestionBatchPage
		if err := decodeRenderDocument(document, &page); err != nil {
			return RenderedMailbox{}, err
		}
		return RenderQuestionBatchPage(page, input, p)
	}
	var result map[string]any
	var err error
	if method == ToolQuestionBatchSubmit {
		var input QuestionBatchSubmitInput
		_ = decodeOneCallInput(raw, &input)
		result, err = room.SubmitQuestionBatch(Use(ctx), input.MessageID, input.Answers, input.IdempotencyKey)
	} else {
		var input QuestionBatchWithdrawInput
		_ = decodeOneCallInput(raw, &input)
		result, err = room.WithdrawQuestionBatch(Use(ctx), input.MessageID, input.IdempotencyKey)
	}
	if err != nil {
		var answered interface{ APIErrorCode() string }
		if !errors.As(err, &answered) {
			// No answer from the core: the change may or may not have been made.
			return RenderedMailbox{}, fmt.Errorf("outcome unknown: Teamup did not answer (%w). Retry with the same idempotency_key and fields: a change that was made is reported, not repeated", err)
		}
		return RenderedMailbox{}, err
	}
	var receipt struct {
		MessageID      string `json:"message_id"`
		State          string `json:"state"`
		Sequence       int64  `json:"sequence"`
		ReplyStatus    string `json:"reply_status"`
		ReplyMessageID string `json:"reply_message_id"`
	}
	if err := decodeRenderDocument(result, &receipt); err != nil || receipt.State == "" {
		return RenderedMailbox{}, errors.New("the question batch was handled, but its result could not be read; read the message")
	}
	var text string
	switch {
	case receipt.State == "withdrawn":
		text = fmt.Sprintf("Withdrew the questions on %s (sequence %d).", receipt.MessageID, receipt.Sequence)
	case receipt.ReplyStatus == "asker_unavailable":
		text = fmt.Sprintf("Answered the questions on %s (sequence %d). Your answers are saved; the asker is no longer active, so no reply was sent.", receipt.MessageID, receipt.Sequence)
	default:
		text = fmt.Sprintf("Answered the questions on %s (sequence %d); your answers were sent to the asker as %s.", receipt.MessageID, receipt.Sequence, receipt.ReplyMessageID)
	}
	return renderReactionText(text, p, false)
}

// QuestionBatchPage is one page of the caller's answerer queue.
type QuestionBatchPage struct {
	Items             []map[string]any `json:"items"`
	NextAfterSequence int64            `json:"next_after_sequence"`
	HasMore           bool             `json:"has_more"`
	// Total counts the open batches; it is null for answered and withdrawn.
	Total *int64 `json:"total"`
}

// RenderQuestionBatchPage presents the largest in-order prefix that fits. Its
// continuation is the last presented item's accepted_sequence, never the
// last fetched one, so a withheld batch is not skipped.
func RenderQuestionBatchPage(page QuestionBatchPage, query QuestionBatchesRequest, p MailboxPresentation) (RenderedMailbox, error) {
	var err error
	p, err = p.resolved()
	if err != nil {
		return RenderedMailbox{}, err
	}
	if p.MaxBytes <= 0 || p.EncodedSize == nil || p.ExcerptBytes <= 0 {
		return RenderedMailbox{}, errors.New("question batch rendering requires a positive byte budget, an output encoder and an excerpt size")
	}
	entries, err := decodeRenderEntries(MailboxPage{Messages: page.Items}, query.AfterSequence)
	if err != nil {
		return RenderedMailbox{}, err
	}
	if len(entries) == 0 && page.HasMore {
		return RenderedMailbox{}, errors.New("Teamup question batches omitted an item needed for continuation")
	}
	queue := questionQueue{request: query, total: page.Total}
	render := func(count int, oversized bool, plan reactionPlan) (RenderedMailbox, error) {
		return renderMessagePrefix(entries[:count], MailboxRequest{}, p, false, page.HasMore || count < len(entries), oversized, nil, plan, &queue)
	}
	var best RenderedMailbox
	found, selected := false, 0
	start := 1
	if len(entries) == 0 {
		start = 0
	}
	for count := start; count <= len(entries); count++ {
		candidate, err := render(count, false, nil)
		if err != nil {
			return RenderedMailbox{}, err
		}
		if candidate.EncodedBytes <= p.MaxBytes {
			best, found, selected = candidate, true, count
		}
	}
	if found {
		return fitReactions(entries[:selected], best, p.MaxBytes, func(plan reactionPlan) (RenderedMailbox, error) {
			return render(selected, false, plan)
		})
	}
	return render(min(1, len(entries)), true, nil)
}

// questionQueue makes renderMessagePrefix present a queue page footer.
type questionQueue struct {
	request QuestionBatchesRequest
	total   *int64
}

func (queue *questionQueue) footer(text *strings.Builder, entries []renderedEntry, more bool) error {
	state := queue.request.State
	if state == "" {
		state = "open"
	}
	if len(entries) == 0 {
		fmt.Fprintf(text, "No %s question batches in this page.\n", state)
	}
	if more && len(entries) > 0 {
		next := queue.request
		next.AfterSequence = entries[len(entries)-1].sequence
		encoded, err := json.Marshal(next)
		if err != nil {
			return err
		}
		fmt.Fprintf(text, "More question batches: call question_batches with %s.\n", encoded)
	}
	if queue.total != nil {
		fmt.Fprintf(text, "%d %s question %s for you in total.", *queue.total, state, pluralWord(*queue.total, "batch", "batches"))
	}
	return nil
}

func pluralWord(count int64, one, many string) string {
	if count == 1 {
		return one
	}
	return many
}

type renderQuestionBatch struct {
	AnswererMemberID string `json:"answerer_member_id"`
	State            string `json:"state"`
	Sequence         int64  `json:"sequence"`
	Questions        []struct {
		ID      string `json:"id"`
		Prompt  string `json:"prompt"`
		Choices []struct {
			ID          string `json:"id"`
			Label       string `json:"label"`
			Recommended bool   `json:"recommended"`
		} `json:"choices"`
		MultiSelect bool `json:"multi_select"`
	} `json:"questions"`
	Answers []struct {
		QuestionID string   `json:"question_id"`
		ChoiceIDs  []string `json:"choice_ids"`
		Text       string   `json:"text"`
	} `json:"answers"`
	ClosedByMemberID string     `json:"closed_by_member_id"`
	ClosedAt         *time.Time `json:"closed_at"`
	ReplyStatus      string     `json:"reply_status"`
	ReplyMessageID   string     `json:"reply_message_id"`
}

// writeRenderedQuestionBatch presents a message's batch whole, after its
// body: every question and choice with its exact ID, which an answer must
// name, then the answers once given.
func writeRenderedQuestionBatch(text *strings.Builder, message *renderMessage, labels map[string]string, self string) {
	batch := message.QuestionBatch
	if batch == nil {
		return
	}
	// As for recipients, the reading member is "you".
	name := func(id string) string {
		if id == self {
			return "you"
		}
		return labels[id]
	}
	fmt.Fprintf(text, "Questions for %s (%s, sequence %d):\n", name(batch.AnswererMemberID), batch.State, batch.Sequence)
	answers := make(map[string]int, len(batch.Answers))
	for index, answer := range batch.Answers {
		answers[answer.QuestionID] = index
	}
	for _, question := range batch.Questions {
		kind := "text answer"
		switch {
		case len(question.Choices) > 0 && question.MultiSelect:
			kind = "choose any"
		case len(question.Choices) > 0:
			kind = "single choice"
		}
		fmt.Fprintf(text, "[%s] %s  (%s)\n", quotedQuestionID(question.ID), question.Prompt, kind)
		for _, choice := range question.Choices {
			fmt.Fprintf(text, "  [%s] %s", quotedQuestionID(choice.ID), choice.Label)
			if choice.Recommended {
				text.WriteString(" (recommended)")
			}
			text.WriteString("\n")
		}
		if index, answered := answers[question.ID]; answered {
			answer := batch.Answers[index]
			if len(answer.ChoiceIDs) > 0 {
				fmt.Fprintf(text, "  Answer: %s\n", quotedQuestionIDs(answer.ChoiceIDs))
			}
			if answer.Text != "" {
				fmt.Fprintf(text, "  Answer text:\n%s\n", answer.Text)
			}
		}
	}
	switch batch.State {
	case "answered":
		when := ""
		if batch.ClosedAt != nil {
			when = " at " + batch.ClosedAt.UTC().Format("2006-01-02 15:04 UTC")
		}
		if batch.ReplyStatus == "asker_unavailable" {
			fmt.Fprintf(text, "Answered by %s%s; the asker was no longer active, so no reply was sent.\n", name(batch.ClosedByMemberID), when)
		} else {
			fmt.Fprintf(text, "Answered by %s%s; reply %s.\n", name(batch.ClosedByMemberID), when, batch.ReplyMessageID)
		}
	case "withdrawn":
		fmt.Fprintf(text, "Withdrawn by %s.\n", name(batch.ClosedByMemberID))
	}
}

// QuestionBatchSendSchema is the JSON schema of send's question_batch for
// adapters that declare their tools by hand.
func QuestionBatchSendSchema() map[string]any {
	text := map[string]any{"type": "string"}
	choice := map[string]any{"type": "object", "additionalProperties": false, "required": []string{"id", "label"},
		"properties": map[string]any{"id": text, "label": text, "recommended": map[string]any{"type": "boolean"}}}
	question := map[string]any{"type": "object", "additionalProperties": false, "required": []string{"id", "prompt"},
		"properties": map[string]any{"id": text, "prompt": text, "multi_select": map[string]any{"type": "boolean"},
			"choices": map[string]any{"type": "array", "items": choice}}}
	return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"answerer_member_id", "questions"},
		"description": "Optional questions for one recipient, answered all at once with question_batch_submit; they share max_message_bytes with the text.",
		"properties": map[string]any{"answerer_member_id": text,
			"questions": map[string]any{"type": "array", "minItems": 1, "items": question}}}
}

// QuestionBatchToolSchema is the JSON schema of one Q&A tool's input.
func QuestionBatchToolSchema(tool string) map[string]any {
	text := map[string]any{"type": "string"}
	key := map[string]any{"type": "string", "pattern": "^[A-Za-z0-9._~-]{1,128}$"}
	object := func(properties map[string]any, required ...string) map[string]any {
		if required == nil {
			required = []string{}
		}
		return map[string]any{"type": "object", "additionalProperties": false, "required": required, "properties": properties}
	}
	switch tool {
	case ToolQuestionBatchSubmit:
		answer := object(map[string]any{"question_id": text, "choice_ids": map[string]any{"type": "array", "items": text}, "text": text}, "question_id")
		return object(map[string]any{"message_id": text, "answers": map[string]any{"type": "array", "minItems": 1, "items": answer},
			"idempotency_key": key}, "message_id", "answers", "idempotency_key")
	case ToolQuestionBatchWithdraw:
		return object(map[string]any{"message_id": text, "idempotency_key": key}, "message_id", "idempotency_key")
	default:
		return object(map[string]any{"state": map[string]any{"type": "string", "enum": []string{"open", "answered", "withdrawn"}},
			"after_sequence": map[string]any{"type": "integer", "minimum": 0},
			"limit":          map[string]any{"type": "integer", "minimum": 1, "maximum": 100}})
	}
}
