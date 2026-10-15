package copilotbridge

import "github.com/modelcontextprotocol/go-sdk/mcp"

// Q&A batch inputs mirror the connector's shared tool inputs: plugins cannot
// import the connector package that defines them. The bound hold validates
// them and the core authorizes them.
type questionBatchInput struct {
	AnswererMemberID string          `json:"answerer_member_id" jsonschema:"the recipient who answers; one of recipient_member_ids"`
	Questions        []questionInput `json:"questions" jsonschema:"the questions in order; at least one"`
}
type questionInput struct {
	ID          string                `json:"id" jsonschema:"your short ID for the question, unique in the batch"`
	Prompt      string                `json:"prompt"`
	Choices     []questionChoiceInput `json:"choices,omitempty" jsonschema:"choices to pick from; omit for a text-only question"`
	MultiSelect bool                  `json:"multi_select,omitempty" jsonschema:"allow several choices; one by default"`
}
type questionChoiceInput struct {
	ID          string `json:"id" jsonschema:"your short ID for the choice, unique in its question"`
	Label       string `json:"label"`
	Recommended bool   `json:"recommended,omitempty" jsonschema:"label this choice as recommended; it is not selected"`
}
type questionAnswerInput struct {
	QuestionID string   `json:"question_id"`
	ChoiceIDs  []string `json:"choice_ids,omitempty" jsonschema:"the chosen choice IDs; at most one unless the question allows several"`
	Text       string   `json:"text,omitempty" jsonschema:"custom answer text, kept exactly as written"`
}
type questionSubmitInput struct {
	MessageID      string                `json:"message_id" jsonschema:"full msg_ ID of the message with the questions"`
	Answers        []questionAnswerInput `json:"answers" jsonschema:"one answer per question, each with a choice or non-blank text"`
	IdempotencyKey string                `json:"idempotency_key" jsonschema:"caller-chosen operation ID; reuse this exact value and the same answers when retrying an uncertain call"`
}
type questionWithdrawInput struct {
	MessageID      string `json:"message_id" jsonschema:"full msg_ ID of the message with the questions"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"caller-chosen operation ID; reuse this exact value when retrying an uncertain call"`
}
type questionBatchesInput struct {
	State         string `json:"state,omitempty" jsonschema:"open (default), answered or withdrawn"`
	AfterSequence int64  `json:"after_sequence,omitempty" jsonschema:"continue after this accepted_sequence, as returned"`
	Limit         int    `json:"limit,omitempty" jsonschema:"items per page, 1 to 100; the result budget may present fewer"`
}

func (bridge *Bridge) registerQuestionBatchTools(server *mcp.Server) {
	addTool[questionSubmitInput](bridge, server, "question_batch_submit", "Answer a Teamup question batch addressed to you, all at once: one answer per question, each with the chosen choice IDs and/or custom text, using the IDs shown with the questions; each is a JSON string in brackets, like [\"q1\"], so pass \"q1\". This saves your answers, closes the batch as answered and sends the asker one ordinary reply. It cannot be changed afterwards. Reuse the exact idempotency_key and answers after an uncertain response.")
	addTool[questionWithdrawInput](bridge, server, "question_batch_withdraw", "Withdraw a question batch you asked that is still open. Nothing is sent. It cannot be reopened; ask again with a new message. Reuse the exact idempotency_key after an uncertain response.")
	addTool[questionBatchesInput](bridge, server, "question_batches", "List the question batches waiting for your answer, oldest first (state open by default; answered and withdrawn are for reference). Follow the returned after_sequence for more. Answer with question_batch_submit.")
}
