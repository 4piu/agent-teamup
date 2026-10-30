package chat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/messagewire"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/internal/storage"
)

const (
	maxMessageContentBytes = settings.MaxMessageBytesCeiling
	maxMessageRecipients   = 128
	maxSelectorProvenance  = 16 << 10
	maxCorrelationIDBytes  = 256
)

var externalSystemPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

type preparedMessageRequest struct {
	request           SendMessageRequest
	recipients        []string
	canonicalSelector json.RawMessage
	// questionBatch is the canonical batch JSON, nil without a batch. It is
	// stored, digested and counted against max_message_bytes with the text.
	questionBatch json.RawMessage
	// mentions is the canonical mentions JSON, nil without mentions. It is
	// digested and counted against max_message_bytes with the text.
	mentions json.RawMessage
	digest   [sha256.Size]byte
}

type canonicalMessageRequest struct {
	ChannelID        string          `json:"channel_id"`
	RecipientIDs     []string        `json:"recipient_ids"`
	ContentFormat    string          `json:"content_format"`
	ContentText      string          `json:"content_text"`
	Priority         string          `json:"priority"`
	ReplyToMessageID string          `json:"reply_to_message_id"`
	ReplyBy          *string         `json:"reply_by,omitempty"`
	ReplyWithinMS    *int64          `json:"reply_within_ms,omitempty"`
	Selector         json.RawMessage `json:"selector_provenance,omitempty"`
	CorrelationID    string          `json:"correlation_id"`
	// Absent for a send without attachments, so earlier digests still match.
	Attachments []canonicalAttachment `json:"attachments,omitempty"`
	// Absent for a send without a question batch, likewise.
	QuestionBatch json.RawMessage `json:"question_batch,omitempty"`
	// Absent for a send without mentions, likewise.
	Mentions       json.RawMessage `json:"mentions,omitempty"`
	AcknowledgeIDs []string        `json:"acknowledge_ids,omitempty"`
}

type canonicalAttachment struct {
	FileName  string `json:"file_name"`
	MediaType string `json:"media_type"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

// Store the complete repository projection, bypassing Message.MarshalJSON's
// smaller historical log shape, so retries retain the original receipt.
type storedSendMessage Message
type sendAcknowledgmentReceipt struct {
	Message         storedSendMessage
	Acknowledgments []AckItem
}

type messageAdmission struct {
	actor  Actor
	sender Member
	bridge *BridgeMessageActor
	source *BridgeSource
	digest [sha256.Size]byte
	// renamed collects attachment files stored by this admission.
	renamed *[]string
}

// SendMessage admits an immutable message. It authenticates/fences the sender
// durably, but read APIs below deliberately leave transport authentication to
// R3 so one policy is not duplicated between repository and HTTP layers.
func (r *Repository) SendMessage(ctx context.Context, actor Actor, request SendMessageRequest) (_ SendMessageResult, err error) {
	var renamed []string
	defer func() {
		// Files not admitted: the incoming ones a replay or failure left, and
		// any stored by a transaction that did not commit.
		DiscardStaged(request.Attachments)
		if err != nil {
			for _, path := range renamed {
				os.Remove(path)
			}
		}
	}()
	prepared, err := prepareMessageRequest(request)
	if err != nil {
		return SendMessageResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.flushPendingTerminals(ctx); err != nil {
		return SendMessageResult{}, err
	}

	var result SendMessageResult
	err = r.withWrite(ctx, func(tx *sql.Tx) error {
		if _, err := readableChannel(ctx, tx, viewerFromActor(actor), prepared.request.ChannelID); err != nil {
			return err
		}
		sender, err := r.authorizeMessageSender(ctx, tx, actor)
		if err != nil {
			return err
		}
		if _, deleting := r.deletingChannels[request.ChannelID]; deleting {
			return ErrChannelBusy
		}
		replayed, found, err := r.findMessageReplay(ctx, tx, sender.ID, request.IdempotencyKey, prepared.digest, request.AcknowledgeIDs != nil)
		if err != nil {
			return err
		}
		if found {
			result = replayed
			result.Replayed = true
			return nil
		}

		result, err = r.admitMessageTx(ctx, tx, prepared, messageAdmission{
			actor: actor, sender: sender, digest: prepared.digest,
			renamed: &renamed,
		})
		return err
	})
	if err == nil && !result.Replayed {
		r.scheduleReplyDeadline()
	}
	return result, err
}

// SendBridgeMessage admits one message represented as the project's human while
// retaining and projecting the complete immutable service/source chain.
func (r *Repository) SendBridgeMessage(ctx context.Context, bridge BridgeMessageActor, source BridgeSource, request SendMessageRequest) (SendMessageResult, error) {
	if err := validateBridgeSource(source); err != nil {
		return SendMessageResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if len(request.Attachments) > 0 {
		DiscardStaged(request.Attachments)
		return SendMessageResult{}, fmt.Errorf("%w: bridge messages do not carry attachments", ErrInvalidRequest)
	}
	prepared, err := prepareMessageRequest(request)
	if err != nil {
		return SendMessageResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	prepared.digest = bridgeMessageDigest(prepared.digest, source)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.flushPendingTerminals(ctx); err != nil {
		return SendMessageResult{}, err
	}
	var result SendMessageResult
	err = r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeBridgeMessage(ctx, tx, bridge); err != nil {
			return err
		}
		if _, deleting := r.deletingChannels[request.ChannelID]; deleting {
			return ErrChannelBusy
		}
		var humanID string
		if err := tx.QueryRowContext(ctx, "SELECT member_id FROM members WHERE kind = 'human' AND status = 'active'").Scan(&humanID); errors.Is(err, sql.ErrNoRows) {
			return ErrForbidden
		} else if err != nil {
			return fmt.Errorf("resolve represented human: %w", err)
		}
		sender, err := getMemberTx(ctx, tx, humanID, "")
		if err != nil {
			return err
		}
		replayed, found, err := r.findBridgeMessageReplay(ctx, tx, bridge.ServiceID, request.IdempotencyKey, prepared.digest)
		if err != nil {
			return err
		}
		if found {
			result = replayed
			result.Replayed = true
			return nil
		}
		source.Kind, source.ServiceID, source.PluginID = "bridge", bridge.ServiceID, bridge.PluginID
		result, err = r.admitMessageTx(ctx, tx, prepared, messageAdmission{
			actor: Actor{Role: session.RoleOperator, MemberID: humanID}, sender: sender,
			bridge: &bridge, source: &source, digest: prepared.digest,
		})
		return err
	})
	return result, err
}

func (r *Repository) admitMessageTx(ctx context.Context, tx *sql.Tx, prepared preparedMessageRequest, admission messageAdmission) (SendMessageResult, error) {
	request := prepared.request
	if err := r.checkMessageSize(prepared.contentBytes()); err != nil {
		return SendMessageResult{}, err
	}
	if request.QuestionBatch != nil && request.QuestionBatch.AnswererMemberID == admission.sender.ID {
		return SendMessageResult{}, fmt.Errorf("%w: the question batch answerer cannot be its sender", ErrInvalidRequest)
	}
	channel, err := readableChannel(ctx, tx, viewerFromActor(admission.actor), request.ChannelID)
	if err != nil {
		return SendMessageResult{}, err
	}
	if channel.Kind == "private_mail" {
		return SendMessageResult{}, ErrTeamupMail
	}
	var channelStatus string
	if err := tx.QueryRowContext(ctx, "SELECT status FROM channels WHERE channel_id = ?", request.ChannelID).Scan(&channelStatus); errors.Is(err, sql.ErrNoRows) {
		return SendMessageResult{}, ErrNotFound
	} else if err != nil {
		return SendMessageResult{}, fmt.Errorf("validate message channel: %w", err)
	} else if channelStatus != "active" {
		return SendMessageResult{}, ErrChannelArchived
	}
	if err := validateMentionTargetsTx(ctx, tx, request.ContentText, request.Mentions); err != nil {
		return SendMessageResult{}, err
	}
	if request.ReplyToMessageID != "" {
		if err := readableMessage(ctx, tx, viewerFromActor(admission.actor), request.ReplyToMessageID); err != nil {
			return SendMessageResult{}, err
		}
		var systemSender int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM messages m JOIN members s ON s.member_id=m.sender_member_id WHERE m.message_id=? AND s.kind='system'", request.ReplyToMessageID).Scan(&systemSender); err != nil {
			return SendMessageResult{}, err
		}
		if systemSender != 0 {
			return SendMessageResult{}, ErrTeamupMail
		}
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT 1 FROM messages WHERE message_id = ?", request.ReplyToMessageID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
			return SendMessageResult{}, ErrNotFound
		} else if err != nil {
			return SendMessageResult{}, fmt.Errorf("validate reply target: %w", err)
		}
	}
	for _, recipientID := range prepared.recipients {
		var status string
		err := tx.QueryRowContext(ctx, `SELECT status FROM members WHERE member_id = ? AND kind<>'system'`, recipientID).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return SendMessageResult{}, ErrNotFound
		}
		if err != nil {
			return SendMessageResult{}, fmt.Errorf("validate message recipient: %w", err)
		}
		if status != string(MemberActive) {
			return SendMessageResult{}, ErrMemberDismissed
		}
	}
	now := r.now()
	replyBy, err := replyDeadline(request, now)
	if err != nil {
		return SendMessageResult{}, err
	}
	messageID, err := r.generateID("msg")
	if err != nil {
		return SendMessageResult{}, err
	}
	sequence, err := r.appendMessageAcceptedEvent(ctx, tx, admission.actor, messageID,
		request.IdempotencyKey, request.CorrelationID, now.UnixMicro(), prepared.recipients)
	if err != nil {
		return SendMessageResult{}, err
	}
	var replyID, selector, correlation, replyByUS any
	if request.ReplyToMessageID != "" {
		replyID = request.ReplyToMessageID
	}
	if len(prepared.canonicalSelector) != 0 {
		selector = string(prepared.canonicalSelector)
	}
	if request.CorrelationID != "" {
		correlation = request.CorrelationID
	}
	if replyBy != nil {
		replyByUS = replyBy.UnixMicro()
	}
	// The authenticated session that sent it, for exact per-turn room-action
	// attribution. A bridge admission has no logical session and stays null.
	var senderSession any
	if admission.actor.SessionID != "" {
		senderSession = admission.actor.SessionID
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO messages(
message_id, accepted_sequence, sender_member_id, channel_id, content_format,
content_text, priority, reply_to_message_id, selector_provenance_json,
correlation_id, created_at_us, sender_session_id, reply_by_us) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		messageID, sequence, admission.sender.ID, request.ChannelID, request.ContentFormat,
		request.ContentText, request.Priority, replyID, selector, correlation, now.UnixMicro(), senderSession, replyByUS); err != nil {
		return SendMessageResult{}, fmt.Errorf("insert message: %w", err)
	}
	for _, recipientID := range prepared.recipients {
		if _, err := tx.ExecContext(ctx, "INSERT INTO message_recipients(message_id, recipient_member_id, accepted_sequence) VALUES(?, ?, ?)", messageID, recipientID, sequence); err != nil {
			return SendMessageResult{}, fmt.Errorf("insert message recipient: %w", err)
		}
	}
	if len(request.Attachments) > 0 {
		if err := r.admitAttachmentsTx(ctx, tx, messageID, request.Attachments, admission.renamed); err != nil {
			return SendMessageResult{}, err
		}
	}
	if request.QuestionBatch != nil {
		if err := insertQuestionBatchTx(ctx, tx, messageID, sequence, request.QuestionBatch); err != nil {
			return SendMessageResult{}, err
		}
	}
	if err := insertMentionsTx(ctx, tx, messageID, request.Mentions, "author", nil, now.UnixMicro()); err != nil {
		return SendMessageResult{}, err
	}
	if err := insertMailboxEntriesTx(ctx, tx, messageID, request.ChannelID, sequence, request.Priority, prepared.recipients); err != nil {
		return SendMessageResult{}, err
	}
	if request.ReplyToMessageID != "" {
		if err := r.recordReplyTx(ctx, tx, admission.sender.ID, request.ReplyToMessageID, now); err != nil {
			return SendMessageResult{}, err
		}
	}
	if admission.bridge == nil {
		if _, err := tx.ExecContext(ctx, `INSERT INTO idempotency_records(
project_id, actor_kind, actor_member_id, actor_scope, operation, idempotency_key,
request_digest_sha256, result_message_id, created_at_us) VALUES(?, 'member', ?, ?, 'message.create', ?, ?, ?, ?)`,
			r.store.ProjectID(), admission.sender.ID, "member:"+admission.sender.ID, request.IdempotencyKey,
			admission.digest[:], messageID, now.UnixMicro()); err != nil {
			return SendMessageResult{}, fmt.Errorf("record message idempotency: %w", err)
		}
	} else if err := r.recordBridgeAdmission(ctx, tx, *admission.bridge, *admission.source,
		admission.sender.ID, sequence, messageID, request, admission.digest, now.UnixMicro()); err != nil {
		return SendMessageResult{}, err
	}
	result, err := loadSendMessageResultTx(ctx, tx, admission.sender.ID, messageID)
	if err != nil {
		return SendMessageResult{}, err
	}
	if admission.bridge == nil && len(request.AcknowledgeIDs) > 0 {
		result.Acknowledgments = make([]AckItem, 0, len(request.AcknowledgeIDs))
		for _, id := range request.AcknowledgeIDs {
			item, err := r.acknowledgeItemTx(ctx, tx, admission.actor, admission.sender.ID, id, now.UnixMicro())
			if err != nil {
				return SendMessageResult{}, err
			}
			result.Acknowledgments = append(result.Acknowledgments, item)
		}

	}
	// A batch's receipt is measured with its largest fixed terminal metadata,
	// so it still fits once the batch closes; answers are budgeted at submit.
	// Mentions are measured with their current names, as loaded.
	measured := result.Message.Document()
	if measured.QuestionBatch != nil {
		terminal := messagewire.TerminalQuestionBatchForMeasure(*measured.QuestionBatch, messageID)
		measured.QuestionBatch = &terminal
	}
	var encoded int64
	if result.Acknowledgments != nil {
		encoded, err = messagewire.SendReceiptBytes(measured, request.IdempotencyKey, result.Acknowledgments)
	} else {
		encoded, err = messagewire.SendReceiptBytes(measured, request.IdempotencyKey)
	}
	if err != nil {
		return SendMessageResult{}, err
	}
	if encoded > r.settings.Get().MaxToolResultBytes {
		return SendMessageResult{}, &ErrMessageTooLarge{Setting: "max_tool_result_bytes", Limit: r.settings.Get().MaxToolResultBytes, Size: encoded}
	}
	if result.Acknowledgments != nil {
		body, err := json.Marshal(sendAcknowledgmentReceipt{storedSendMessage(result.Message), result.Acknowledgments})
		if err != nil {
			return SendMessageResult{}, fmt.Errorf("encode send acknowledgment receipt: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO message_send_receipts(message_id, result_json) VALUES(?, ?)`, messageID, string(body)); err != nil {
			return SendMessageResult{}, fmt.Errorf("record send acknowledgment receipt: %w", err)
		}
	}
	return result, nil
}

func replyDeadline(request SendMessageRequest, now time.Time) (*time.Time, error) {
	if request.ReplyBy != nil && request.ReplyWithinMS != nil {
		return nil, &ReplyDeadlineError{Reason: "both_given"}
	}
	var value time.Time
	if request.ReplyBy != nil {
		if *request.ReplyBy == "" {
			return nil, &ReplyDeadlineError{Reason: "invalid_time"}
		}
		parsed, err := time.Parse(time.RFC3339Nano, *request.ReplyBy)
		if err != nil {
			return nil, &ReplyDeadlineError{Reason: "invalid_time"}
		}
		value = parsed.UTC().Truncate(time.Microsecond)
	} else if request.ReplyWithinMS != nil {
		if *request.ReplyWithinMS < 1 {
			return nil, &ReplyDeadlineError{Reason: "invalid_duration"}
		}
		if *request.ReplyWithinMS > 1<<53-1 {
			return nil, &ReplyDeadlineError{Reason: "out_of_range"}
		}
		max := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
		seconds := *request.ReplyWithinMS / 1000
		millis := *request.ReplyWithinMS % 1000
		if seconds > max.Unix()-now.Unix() {
			return nil, &ReplyDeadlineError{Reason: "out_of_range"}
		}
		value = time.Unix(now.Unix()+seconds, int64(now.Nanosecond())+millis*int64(time.Millisecond)).UTC().Truncate(time.Microsecond)
	} else {
		return nil, nil
	}
	if !value.After(now) {
		return nil, &ReplyDeadlineError{Reason: "in_past"}
	}
	if value.After(time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)) {
		return nil, &ReplyDeadlineError{Reason: "out_of_range"}
	}
	return &value, nil
}

func recordBridgeEventAttributionForEntity(
	ctx context.Context, tx *sql.Tx, eventType, entityID, serviceID, representedMemberID string,
) error {
	var sequence int64
	if err := tx.QueryRowContext(ctx, `SELECT sequence FROM durable_events
WHERE event_type = ? AND affected_entity_id = ? ORDER BY sequence DESC LIMIT 1`,
		eventType, entityID).Scan(&sequence); err != nil {
		return fmt.Errorf("resolve bridge event attribution target: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO bridge_event_attribution(
event_sequence, service_id, represented_member_id) VALUES(?, ?, ?)`,
		sequence, serviceID, representedMemberID); err != nil {
		return fmt.Errorf("record bridge event attribution: %w", err)
	}
	return nil
}

func prepareMessageRequest(request SendMessageRequest) (preparedMessageRequest, error) {
	if request.AcknowledgeIDs != nil {
		ids, err := validateAcknowledgmentIDs(request.AcknowledgeIDs)
		if err != nil {
			return preparedMessageRequest{}, err
		}
		request.AcknowledgeIDs = ids
	}
	if err := identity.Validate(request.ChannelID, "chn"); err != nil {
		return preparedMessageRequest{}, errors.New("invalid channel ID")
	}
	if len(request.RecipientIDs) == 0 || len(request.RecipientIDs) > maxMessageRecipients {
		return preparedMessageRequest{}, fmt.Errorf("recipient count must be between 1 and %d", maxMessageRecipients)
	}
	recipients := append([]string(nil), request.RecipientIDs...)
	seen := make(map[string]struct{}, len(recipients))
	for _, recipientID := range recipients {
		if err := identity.Validate(recipientID, "mem"); err != nil {
			return preparedMessageRequest{}, errors.New("invalid recipient member ID")
		}
		if _, duplicate := seen[recipientID]; duplicate {
			return preparedMessageRequest{}, errors.New("duplicate recipient member ID")
		}
		seen[recipientID] = struct{}{}
	}
	sort.Strings(recipients)
	// Size is checked against the configured limits after an exact replay
	// lookup, so lowering a limit never breaks a valid replay. The fixed
	// ceiling only bounds work before that lookup.
	// Text may be empty only when the message carries a file.
	var questionBatch json.RawMessage
	if request.QuestionBatch != nil {
		var err error
		if questionBatch, err = canonicalQuestionBatch(request.QuestionBatch); err != nil {
			return preparedMessageRequest{}, err
		}
		if _, recipient := seen[request.QuestionBatch.AnswererMemberID]; !recipient {
			return preparedMessageRequest{}, errors.New("the question batch answerer must be a recipient")
		}
	}
	if !utf8.ValidString(request.ContentText) || len(request.ContentText) == 0 && len(request.Attachments) == 0 {
		return preparedMessageRequest{}, errors.New("message content is empty or invalid")
	}
	mentions, err := canonicalMentions(request.ContentText, request.Mentions)
	if err != nil {
		return preparedMessageRequest{}, err
	}
	if admittedContentBytes(request.ContentText, questionBatch, mentions) > maxMessageContentBytes {
		return preparedMessageRequest{}, errors.New("message content is too large")
	}
	var attachments []canonicalAttachment
	for _, item := range request.Attachments {
		if err := ValidateAttachmentFileName(item.FileName); err != nil {
			return preparedMessageRequest{}, err
		}
		mediaType, err := NormalizeAttachmentMediaType(item.MediaType)
		if err != nil || mediaType != item.MediaType {
			return preparedMessageRequest{}, errors.New("invalid attachment media type")
		}
		attachments = append(attachments, canonicalAttachment{FileName: item.FileName, MediaType: item.MediaType,
			SizeBytes: item.SizeBytes, SHA256: hex.EncodeToString(item.SHA256[:])})
	}
	if request.ContentFormat != "text/plain" && request.ContentFormat != "text/markdown" {
		return preparedMessageRequest{}, errors.New("invalid message content format")
	}
	if request.Priority == "" {
		request.Priority = "normal"
	}
	switch request.Priority {
	case "urgent", "normal", "low":
	default:
		return preparedMessageRequest{}, errors.New(PriorityRefusal)
	}
	if request.ReplyToMessageID != "" {
		if err := identity.Validate(request.ReplyToMessageID, "msg"); err != nil {
			return preparedMessageRequest{}, errors.New("invalid reply message ID")
		}
	}
	if len(request.CorrelationID) > maxCorrelationIDBytes || !utf8.ValidString(request.CorrelationID) {
		return preparedMessageRequest{}, errors.New("invalid correlation ID")
	}
	if err := validateIdempotencyKey(request.IdempotencyKey); err != nil {
		return preparedMessageRequest{}, err
	}
	selector, err := canonicalJSONObject(request.SelectorProvenance, maxSelectorProvenance, false)
	if err != nil {
		return preparedMessageRequest{}, fmt.Errorf("invalid selector provenance: %w", err)
	}
	canonical := canonicalMessageRequest{
		ChannelID: request.ChannelID, RecipientIDs: recipients,
		ContentFormat: request.ContentFormat, ContentText: request.ContentText,
		Priority: request.Priority, ReplyToMessageID: request.ReplyToMessageID, ReplyBy: request.ReplyBy, ReplyWithinMS: request.ReplyWithinMS,
		Selector: selector, CorrelationID: request.CorrelationID, Attachments: attachments,
		QuestionBatch: questionBatch, Mentions: mentions, AcknowledgeIDs: request.AcknowledgeIDs,
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return preparedMessageRequest{}, fmt.Errorf("canonicalize message request: %w", err)
	}
	return preparedMessageRequest{
		request: request, recipients: recipients,
		canonicalSelector: selector, questionBatch: questionBatch, mentions: mentions, digest: sha256.Sum256(encoded),
	}, nil
}

func canonicalJSONObject(input json.RawMessage, maximum int, defaultEmpty bool) (json.RawMessage, error) {
	if len(input) == 0 {
		if defaultEmpty {
			return json.RawMessage("{}"), nil
		}
		return nil, nil
	}
	if len(input) > maximum {
		return nil, errors.New("JSON object is too large")
	}
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if value == nil {
		return nil, errors.New("value must be a JSON object")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("multiple JSON values")
		}
		return nil, err
	}
	if err := normalizeJSONNumbers(value); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

// normalizeJSONNumbers gives equivalent JSON numbers one representation
// without converting through a bounded-precision floating-point type.
func normalizeJSONNumbers(value any) error {
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			if number, ok := child.(json.Number); ok {
				canonical, err := canonicalJSONNumber(number)
				if err != nil {
					return err
				}
				value[key] = canonical
				continue
			}
			if err := normalizeJSONNumbers(child); err != nil {
				return err
			}
		}
	case []any:
		for index, child := range value {
			if number, ok := child.(json.Number); ok {
				canonical, err := canonicalJSONNumber(number)
				if err != nil {
					return err
				}
				value[index] = canonical
				continue
			}
			if err := normalizeJSONNumbers(child); err != nil {
				return err
			}
		}
	}
	return nil
}

func canonicalJSONNumber(number json.Number) (json.Number, error) {
	text := number.String()
	negative := strings.HasPrefix(text, "-")
	if negative {
		text = text[1:]
	}
	exponent := new(big.Int)
	if index := strings.IndexAny(text, "eE"); index >= 0 {
		if _, ok := exponent.SetString(text[index+1:], 10); !ok {
			return "", errors.New("invalid JSON number exponent")
		}
		text = text[:index]
	}
	fractionLength := 0
	if index := strings.IndexByte(text, '.'); index >= 0 {
		fractionLength = len(text) - index - 1
		text = text[:index] + text[index+1:]
	}
	text = strings.TrimLeft(text, "0")
	if text == "" {
		return json.Number("0"), nil
	}
	exponent.Sub(exponent, big.NewInt(int64(fractionLength)))
	trailing := len(text) - len(strings.TrimRight(text, "0"))
	if trailing > 0 {
		text = text[:len(text)-trailing]
		exponent.Add(exponent, big.NewInt(int64(trailing)))
	}
	if negative {
		text = "-" + text
	}
	if exponent.Sign() != 0 {
		text += "e" + exponent.String()
	}
	return json.Number(text), nil
}

func validateIdempotencyKey(key string) error {
	if len(key) == 0 || len(key) > 128 {
		return errors.New("invalid idempotency key length")
	}
	for _, char := range key {
		if char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z' ||
			char >= '0' && char <= '9' || strings.ContainsRune("._~-", char) {
			continue
		}
		return errors.New("invalid idempotency key character")
	}
	return nil
}

func (r *Repository) authorizeMessageSender(ctx context.Context, tx *sql.Tx, actor Actor) (Member, error) {
	if actor.SessionID == "" || actor.MemberID == "" {
		return Member{}, ErrForbidden
	}
	if _, terminal := r.pendingTerminals[actor.SessionID]; terminal {
		return Member{}, ErrForbidden
	}
	var role, memberID, status string
	var sessionEpoch sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT role, acting_member_id, status, member_epoch
FROM logical_sessions
WHERE session_id = ? AND server_instance_id = ? AND expires_at_us > ?`,
		actor.SessionID, r.sessions.ServerInstanceID(), r.now().UnixMicro()).Scan(&role, &memberID, &status, &sessionEpoch)
	if errors.Is(err, sql.ErrNoRows) || err == nil && status != "active" {
		return Member{}, ErrForbidden
	}
	if err != nil {
		return Member{}, fmt.Errorf("authorize message sender: %w", err)
	}
	if role != string(actor.Role) || memberID != actor.MemberID {
		return Member{}, ErrForbidden
	}
	member, err := getMemberTx(ctx, tx, actor.MemberID, "")
	if err != nil || member.Membership != MemberActive {
		return Member{}, ErrForbidden
	}
	if actor.Role == session.RoleOperator {
		if member.Kind != MemberHuman {
			return Member{}, ErrForbidden
		}
		return member, nil
	}
	if actor.Role != session.RoleAgent || member.Kind != MemberAgent || member.CurrentSessionID != actor.SessionID {
		return Member{}, ErrSessionFence
	}
	if !sessionEpoch.Valid || sessionEpoch.Int64 != member.AuthorityEpoch {
		return Member{}, ErrMemberDismissed
	}
	return member, nil
}

func (r *Repository) findMessageReplay(
	ctx context.Context,
	tx *sql.Tx,
	senderID, key string,
	digest [sha256.Size]byte,
	withAcknowledgments bool,
) (SendMessageResult, bool, error) {
	var storedDigest []byte
	var messageID string
	err := tx.QueryRowContext(ctx, `SELECT request_digest_sha256, result_message_id
FROM idempotency_records
WHERE project_id = ? AND actor_scope = ? AND operation = 'message.create' AND idempotency_key = ?`,
		r.store.ProjectID(), "member:"+senderID, key).Scan(&storedDigest, &messageID)
	if errors.Is(err, sql.ErrNoRows) {
		return SendMessageResult{}, false, nil
	}
	if err != nil {
		return SendMessageResult{}, false, fmt.Errorf("read message idempotency: %w", err)
	}
	if !bytes.Equal(storedDigest, digest[:]) {
		return SendMessageResult{}, false, ErrIdempotencyConflict
	}
	if withAcknowledgments {
		var body string
		if err := tx.QueryRowContext(ctx, `SELECT result_json FROM message_send_receipts WHERE message_id = ?`, messageID).Scan(&body); err != nil {
			return SendMessageResult{}, false, fmt.Errorf("read send acknowledgment receipt: %w", err)
		}
		var receipt sendAcknowledgmentReceipt
		if err := json.Unmarshal([]byte(body), &receipt); err != nil {
			return SendMessageResult{}, false, fmt.Errorf("decode send acknowledgment receipt: %w", err)
		}
		message := Message(receipt.Message)
		if bytes.Equal(message.SelectorProvenance, []byte("null")) {
			message.SelectorProvenance = nil
		}
		return SendMessageResult{Message: message, Acknowledgments: receipt.Acknowledgments}, true, nil
	}
	result, err := loadSendMessageResultTx(ctx, tx, senderID, messageID)
	return result, true, err
}

func validateBridgeSource(source BridgeSource) error {
	if !externalSystemPattern.MatchString(source.ExternalSystem) {
		return errors.New("invalid external system")
	}
	if source.ExternalActorRef != strings.TrimSpace(source.ExternalActorRef) ||
		len(source.ExternalActorRef) == 0 || len(source.ExternalActorRef) > 256 ||
		!utf8.ValidString(source.ExternalActorRef) || strings.ContainsRune(source.ExternalActorRef, 0) {
		return errors.New("invalid external actor reference")
	}
	return nil
}

func bridgeMessageDigest(base [sha256.Size]byte, source BridgeSource) [sha256.Size]byte {
	encoded, _ := json.Marshal(struct {
		Base             []byte `json:"base"`
		ExternalSystem   string `json:"external_system"`
		ExternalActorRef string `json:"external_actor_ref"`
	}{base[:], source.ExternalSystem, source.ExternalActorRef})
	return sha256.Sum256(encoded)
}

func (r *Repository) authorizeBridgeMessage(ctx context.Context, tx *sql.Tx, bridge BridgeMessageActor) error {
	if identity.Validate(bridge.SessionID, "ses") != nil || identity.Validate(bridge.ServiceID, "svc") != nil ||
		bridge.ServerInstanceID == "" || bridge.PluginID == "" || bridge.EnablementRevision < 1 {
		return ErrBridgeServiceFence
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
SELECT 1
FROM plugin_service_sessions s
JOIN plugin_service_current_sessions c
  ON c.service_id = s.service_id AND c.session_id = s.session_id
JOIN plugin_enablements e ON e.service_id = s.service_id
WHERE s.session_id = ? AND s.service_id = ? AND s.server_instance_id = ?
  AND s.enablement_revision = ? AND s.status = 'active' AND s.expires_at_us > ?
  AND e.plugin_id = ? AND e.enabled = 1 AND e.revision = s.enablement_revision)`, bridge.SessionID, bridge.ServiceID,
		bridge.ServerInstanceID, bridge.EnablementRevision, r.now().UnixMicro(), bridge.PluginID).Scan(&allowed)
	if err != nil {
		return fmt.Errorf("authorize bridge service: %w", err)
	}
	if !allowed {
		return ErrBridgeServiceFence
	}
	return nil
}

func (r *Repository) findBridgeMessageReplay(ctx context.Context, tx *sql.Tx, serviceID, key string, digest [sha256.Size]byte) (SendMessageResult, bool, error) {
	var storedDigest []byte
	var messageID string
	err := tx.QueryRowContext(ctx, `SELECT request_digest_sha256, result_message_id
FROM bridge_message_idempotency
WHERE project_id = ? AND service_id = ? AND idempotency_key = ?`,
		r.store.ProjectID(), serviceID, key).Scan(&storedDigest, &messageID)
	if errors.Is(err, sql.ErrNoRows) {
		return SendMessageResult{}, false, nil
	}
	if err != nil {
		return SendMessageResult{}, false, fmt.Errorf("read bridge message idempotency: %w", err)
	}
	if !bytes.Equal(storedDigest, digest[:]) {
		return SendMessageResult{}, false, ErrIdempotencyConflict
	}
	result, err := loadSendMessageResultTx(ctx, tx, "", messageID)
	return result, true, err
}

func (r *Repository) recordBridgeAdmission(
	ctx context.Context, tx *sql.Tx, bridge BridgeMessageActor, source BridgeSource,
	representedMemberID string, sequence int64, messageID string, request SendMessageRequest,
	digest [sha256.Size]byte, createdAtUS int64,
) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO message_bridge_sources(
message_id, service_id, plugin_id, external_system, external_actor_ref, created_at_us)
VALUES(?, ?, ?, ?, ?, ?)`, messageID, bridge.ServiceID, bridge.PluginID,
		source.ExternalSystem, source.ExternalActorRef, createdAtUS); err != nil {
		return fmt.Errorf("record bridge message source: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO bridge_message_idempotency(
project_id, service_id, idempotency_key, request_digest_sha256, result_message_id, created_at_us)
VALUES(?, ?, ?, ?, ?, ?)`, r.store.ProjectID(), bridge.ServiceID, request.IdempotencyKey,
		digest[:], messageID, createdAtUS); err != nil {
		return fmt.Errorf("record bridge message idempotency: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO bridge_event_attribution(
event_sequence, service_id, represented_member_id) VALUES(?, ?, ?)`,
		sequence, bridge.ServiceID, representedMemberID); err != nil {
		return fmt.Errorf("record bridge event attribution: %w", err)
	}
	activityID, err := r.generateID("act")
	if err != nil {
		return err
	}
	var correlation any
	if request.CorrelationID != "" {
		correlation = request.CorrelationID
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO bridge_activity_records(
activity_id, occurred_at_us, service_id, represented_member_id, external_system,
external_actor_ref, action, target_type, target_id, outcome, correlation_id)
VALUES(?, ?, ?, ?, ?, ?, 'bridge.message.create', 'message', ?, 'succeeded', ?)`,
		activityID, createdAtUS, bridge.ServiceID, representedMemberID,
		source.ExternalSystem, source.ExternalActorRef, messageID, correlation); err != nil {
		return fmt.Errorf("record bridge message activity: %w", err)
	}
	return nil
}

func (r *Repository) appendMessageAcceptedEvent(
	ctx context.Context,
	tx *sql.Tx,
	actor Actor,
	messageID, idempotencyKey, correlationID string,
	committedAtUS int64,
	recipients []string,
) (int64, error) {
	eventID, err := r.generateID("evt")
	if err != nil {
		return 0, err
	}
	payload, err := json.Marshal(map[string]any{"recipient_member_ids": recipients})
	if err != nil {
		return 0, err
	}
	var correlation any
	if correlationID != "" {
		correlation = correlationID
	}
	sequence, err := storage.AllocateProjectSequence(ctx, tx)
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO durable_events(
sequence, event_id, event_type, schema_version, committed_at_us, actor_role, actor_member_id,
affected_entity_type, affected_entity_id, operation, idempotency_key, correlation_id, payload_json
) VALUES(?, ?, 'message.accepted', 1, ?, ?, ?, 'message', ?, 'message.create', ?, ?, ?)`,
		sequence, eventID, committedAtUS, actor.Role, actor.MemberID, messageID,
		idempotencyKey, correlation, string(payload))
	if err != nil {
		return 0, fmt.Errorf("append message accepted event: %w", err)
	}
	r.wroteEvent = true
	return sequence, nil
}

// ErrMessageTooLarge names the configured limit a new message exceeds.
type ErrMessageTooLarge struct {
	Setting string
	Limit   int64
	Size    int64
}

func (e *ErrMessageTooLarge) Error() string {
	switch e.Setting {
	case "max_attachment_bytes":
		// Reading stops one byte past the limit, so Size is a lower bound.
		return fmt.Sprintf("an attachment is larger than max_attachment_bytes (%d bytes); send a smaller file", e.Limit)
	case "max_message_attachments":
		return fmt.Sprintf("a message may carry at most max_message_attachments (%d) files; send the rest in another message", e.Limit)
	}
	return fmt.Sprintf("message is %d bytes, over %s (%d); shorten it or split it into several messages", e.Size, e.Setting, e.Limit)
}

func (e *ErrMessageTooLarge) Unwrap() error { return ErrInvalidRequest }

// contentBytes is everything this message admits against max_message_bytes.
func (prepared preparedMessageRequest) contentBytes() int64 {
	return admittedContentBytes(prepared.request.ContentText, prepared.questionBatch, prepared.mentions)
}

// admittedContentBytes sums a message's admitted content: its text and the
// canonical JSON of any structured content it carries (a question batch,
// mentions); absent structured content adds nothing.
// One sum keeps one budget, max_message_bytes, for all of it.
func admittedContentBytes(text string, structured ...json.RawMessage) int64 {
	size := int64(len(text))
	for _, part := range structured {
		size += int64(len(part))
	}
	return size
}

// checkMessageSize applies max_message_bytes to a new message's admitted
// content. The full encoded receipt is checked inside admission, after its
// document is built.
func (r *Repository) checkMessageSize(size int64) error {
	if size > r.settings.Get().MaxMessageBytes {
		return &ErrMessageTooLarge{Setting: "max_message_bytes", Limit: r.settings.Get().MaxMessageBytes, Size: size}
	}
	return nil
}
