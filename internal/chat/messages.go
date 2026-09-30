package chat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
)

const (
	maxMessageContentBytes = 64 << 10
	maxMessageRecipients   = 128
	maxMethodArguments     = 32 << 10
	maxSelectorProvenance  = 16 << 10
	maxCorrelationIDBytes  = 256
)

var methodIDPattern = regexp.MustCompile(`^[a-z0-9._-]+/[a-z0-9._/-]+$`)
var externalSystemPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

type preparedMessageRequest struct {
	request            SendMessageRequest
	recipients         []string
	canonicalArguments json.RawMessage
	canonicalSelector  json.RawMessage
	digest             [sha256.Size]byte
	hasMethod          bool
}

type canonicalMessageRequest struct {
	ChannelID        string             `json:"channel_id"`
	RecipientIDs     []string           `json:"recipient_ids"`
	ContentFormat    string             `json:"content_format"`
	ContentText      string             `json:"content_text"`
	Importance       string             `json:"importance"`
	ReplyToMessageID string             `json:"reply_to_message_id"`
	Selector         json.RawMessage    `json:"selector_provenance,omitempty"`
	CorrelationID    string             `json:"correlation_id"`
	OfflineAgents    OfflineAgentPolicy `json:"offline_agents"`
	MethodID         string             `json:"method_id"`
	ContractVersion  int64              `json:"contract_version"`
	Arguments        json.RawMessage    `json:"arguments,omitempty"`
}

type onlineAgentRecipient struct {
	memberID  string
	sessionID string
	contract  compiledAgentMethod
}

type messageAdmission struct {
	actor     Actor
	sender    Member
	rateScope string
	bridge    *BridgeMessageActor
	source    *BridgeSource
	digest    [sha256.Size]byte
}

// SendMessage admits an immutable message. It authenticates/fences the sender
// durably, but read APIs below deliberately leave transport authentication to
// R3 so one policy is not duplicated between repository and HTTP layers.
func (r *Repository) SendMessage(ctx context.Context, actor Actor, request SendMessageRequest) (SendMessageResult, error) {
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
		sender, err := r.authorizeMessageSender(ctx, tx, actor)
		if err != nil {
			return err
		}
		if _, deleting := r.deletingChannels[request.ChannelID]; deleting {
			return ErrChannelBusy
		}
		replayed, found, err := r.findMessageReplay(ctx, tx, sender.ID, request.IdempotencyKey, prepared.digest)
		if err != nil {
			return err
		}
		if found {
			result = replayed
			result.Replayed = true
			return nil
		}

		result, err = r.admitMessageTx(ctx, tx, prepared, messageAdmission{
			actor: actor, sender: sender, rateScope: createRateScope(actor.Role, sender.ID), digest: prepared.digest,
		})
		return err
	})
	return result, err
}

// SendBridgeMessage admits one message represented as the project's human while
// retaining and projecting the complete immutable service/source chain.
func (r *Repository) SendBridgeMessage(ctx context.Context, bridge BridgeMessageActor, source BridgeSource, request SendMessageRequest) (SendMessageResult, error) {
	if err := validateBridgeSource(source); err != nil {
		return SendMessageResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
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
			rateScope: "service:" + bridge.ServiceID, bridge: &bridge, source: &source, digest: prepared.digest,
		})
		return err
	})
	return result, err
}

func (r *Repository) admitMessageTx(ctx context.Context, tx *sql.Tx, prepared preparedMessageRequest, admission messageAdmission) (SendMessageResult, error) {
	request := prepared.request
	var channelStatus string
	if err := tx.QueryRowContext(ctx, "SELECT status FROM channels WHERE channel_id = ?", request.ChannelID).Scan(&channelStatus); errors.Is(err, sql.ErrNoRows) {
		return SendMessageResult{}, ErrNotFound
	} else if err != nil {
		return SendMessageResult{}, fmt.Errorf("validate message channel: %w", err)
	} else if channelStatus != "active" {
		return SendMessageResult{}, ErrChannelArchived
	}
	if request.ReplyToMessageID != "" {
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT 1 FROM messages WHERE message_id = ?", request.ReplyToMessageID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
			return SendMessageResult{}, ErrNotFound
		} else if err != nil {
			return SendMessageResult{}, fmt.Errorf("validate reply target: %w", err)
		}
	}
	onlineAgents := make([]onlineAgentRecipient, 0, len(prepared.recipients))
	for _, recipientID := range prepared.recipients {
		var kind, status string
		var currentSession sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT m.kind, m.status, a.current_session_id
FROM members m LEFT JOIN agent_members a ON a.member_id = m.member_id
WHERE m.member_id = ?`, recipientID).Scan(&kind, &status, &currentSession)
		if errors.Is(err, sql.ErrNoRows) {
			return SendMessageResult{}, ErrNotFound
		}
		if err != nil {
			return SendMessageResult{}, fmt.Errorf("validate message recipient: %w", err)
		}
		if status != string(MemberActive) {
			return SendMessageResult{}, ErrMemberDismissed
		}
		if kind != string(MemberAgent) {
			continue
		}
		online := false
		if currentSession.Valid {
			err = tx.QueryRowContext(ctx, `SELECT EXISTS(
SELECT 1 FROM logical_sessions
WHERE session_id = ? AND server_instance_id = ? AND role = 'agent' AND status = 'active'
  AND expires_at_us > ?)`, currentSession.String, r.sessions.ServerInstanceID(), r.now().UnixMicro()).Scan(&online)
			if err != nil {
				return SendMessageResult{}, fmt.Errorf("classify agent recipient presence: %w", err)
			}
		}
		if online {
			onlineAgents = append(onlineAgents, onlineAgentRecipient{memberID: recipientID, sessionID: currentSession.String})
		} else if request.OfflineAgents != OfflineAgentsInboxOnly {
			return SendMessageResult{}, fmt.Errorf("%w: %s", ErrAgentOffline, recipientID)
		}
	}
	if len(onlineAgents) > 0 && !prepared.hasMethod && request.OfflineAgents != OfflineAgentsInboxOnly {
		return SendMessageResult{}, fmt.Errorf("%w: delivery method is required for online agent recipients", ErrInvalidRequest)
	}
	if len(onlineAgents) == 0 && prepared.hasMethod {
		return SendMessageResult{}, fmt.Errorf("%w: delivery method is not allowed without an online agent recipient", ErrInvalidRequest)
	}
	if prepared.hasMethod {
		for _, recipient := range onlineAgents {
			if err := rejectManagedFenceTx(ctx, tx, recipient.memberID); err != nil {
				return SendMessageResult{}, err
			}
		}
		if err := r.validateDeliveryAdmission(ctx, tx, prepared, onlineAgents); err != nil {
			return SendMessageResult{}, err
		}
	}
	if err := r.rates.chargeCreate(r.rateClock.Now(), admission.rateScope); err != nil {
		return SendMessageResult{}, err
	}
	now := r.now()
	messageID, err := r.generateID("msg")
	if err != nil {
		return SendMessageResult{}, err
	}
	sequence, err := r.appendMessageAcceptedEvent(ctx, tx, admission.actor, messageID,
		request.IdempotencyKey, request.CorrelationID, now.UnixMicro(), prepared.recipients)
	if err != nil {
		return SendMessageResult{}, err
	}
	var replyID, selector, correlation any
	if request.ReplyToMessageID != "" {
		replyID = request.ReplyToMessageID
	}
	if len(prepared.canonicalSelector) != 0 {
		selector = string(prepared.canonicalSelector)
	}
	if request.CorrelationID != "" {
		correlation = request.CorrelationID
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO messages(
message_id, accepted_sequence, sender_member_id, channel_id, content_format,
content_text, importance, reply_to_message_id, selector_provenance_json,
correlation_id, created_at_us) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		messageID, sequence, admission.sender.ID, request.ChannelID, request.ContentFormat,
		request.ContentText, request.Importance, replyID, selector, correlation, now.UnixMicro()); err != nil {
		return SendMessageResult{}, fmt.Errorf("insert message: %w", err)
	}
	for _, recipientID := range prepared.recipients {
		if _, err := tx.ExecContext(ctx, "INSERT INTO message_recipients(message_id, recipient_member_id) VALUES(?, ?)", messageID, recipientID); err != nil {
			return SendMessageResult{}, fmt.Errorf("insert message recipient: %w", err)
		}
	}
	for _, recipient := range onlineAgents {
		if !prepared.hasMethod {
			break
		}
		deliveryID, err := r.generateID("del")
		if err != nil {
			return SendMessageResult{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO deliveries(
delivery_id, message_id, recipient_member_id, method_id, contract_version,
arguments_json, state, created_at_us, updated_at_us) VALUES(?, ?, ?, ?, ?, ?, 'pending', ?, ?)`,
			deliveryID, messageID, recipient.memberID, request.Method.ID, request.Method.ContractVersion,
			string(prepared.canonicalArguments), now.UnixMicro(), now.UnixMicro()); err != nil {
			return SendMessageResult{}, fmt.Errorf("insert initial delivery: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO delivery_creation_sequences(delivery_id) VALUES(?)", deliveryID); err != nil {
			return SendMessageResult{}, fmt.Errorf("insert delivery creation sequence: %w", err)
		}
		revision := int64(1)
		if err := r.appendEvent(ctx, tx, admission.actor, "delivery.created", "delivery", deliveryID, &revision, nil); err != nil {
			return SendMessageResult{}, err
		}
		if admission.bridge != nil {
			if err := recordBridgeEventAttributionForEntity(ctx, tx, "delivery.created", deliveryID,
				admission.bridge.ServiceID, admission.sender.ID); err != nil {
				return SendMessageResult{}, err
			}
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
	return loadSendMessageResultTx(ctx, tx, messageID)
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

func (r *Repository) validateDeliveryAdmission(
	ctx context.Context,
	tx *sql.Tx,
	prepared preparedMessageRequest,
	recipients []onlineAgentRecipient,
) error {
	if len(recipients) == 0 {
		return nil
	}
	now := r.now()
	unsupported := make([]string, 0)
	invalidArguments := make([]string, 0)
	var baseline *compiledAgentMethod
	contractMismatch := false
	for index := range recipients {
		recipient := &recipients[index]
		contract, ok := r.live.currentMethodContract(
			recipient.memberID, recipient.sessionID,
			prepared.request.Method.ID, prepared.request.Method.ContractVersion, now,
		)
		if !ok {
			unsupported = append(unsupported, recipient.memberID)
			continue
		}
		if _, err := validateContractObject(
			prepared.canonicalArguments, contract.method.MaximumArgumentsBytes, contract.arguments,
		); err != nil {
			invalidArguments = append(invalidArguments, recipient.memberID)
			continue
		}
		recipient.contract = contract
		if baseline == nil {
			baseline = &recipient.contract
		} else if !equalAgentMethodContract(baseline.method, contract.method) {
			contractMismatch = true
		}
	}
	if len(unsupported) != 0 {
		return fmt.Errorf("%w: method is not currently supported by members: %s",
			ErrInvalidRequest, strings.Join(unsupported, ","))
	}
	if len(invalidArguments) != 0 {
		return fmt.Errorf("%w: arguments do not satisfy the method contract for members: %s",
			ErrInvalidRequest, strings.Join(invalidArguments, ","))
	}
	if contractMismatch {
		memberIDs := make([]string, len(recipients))
		for index, recipient := range recipients {
			memberIDs[index] = recipient.memberID
		}
		return fmt.Errorf("%w: method contracts differ across members: %s",
			ErrInvalidRequest, strings.Join(memberIDs, ","))
	}
	return r.enforcePendingDeliveryLimits(ctx, tx, recipients)
}

func (r *Repository) enforcePendingDeliveryLimits(
	ctx context.Context,
	tx *sql.Tx,
	recipients []onlineAgentRecipient,
) error {
	var projectPending int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM deliveries WHERE state = 'pending'").Scan(&projectPending); err != nil {
		return fmt.Errorf("count project pending deliveries: %w", err)
	}
	if projectPending > r.limits.MaxPendingDeliveriesPerProject-len(recipients) {
		return fmt.Errorf("%w: maximum project pending deliveries is %d",
			ErrResourceLimit, r.limits.MaxPendingDeliveriesPerProject)
	}
	for _, recipient := range recipients {
		var pending int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM deliveries
WHERE recipient_member_id = ? AND state = 'pending'`, recipient.memberID).Scan(&pending); err != nil {
			return fmt.Errorf("count recipient pending deliveries: %w", err)
		}
		if pending >= r.limits.MaxPendingDeliveriesPerRecipient {
			return fmt.Errorf("%w: member %s has the maximum %d pending deliveries",
				ErrResourceLimit, recipient.memberID, r.limits.MaxPendingDeliveriesPerRecipient)
		}
	}
	return nil
}

func prepareMessageRequest(request SendMessageRequest) (preparedMessageRequest, error) {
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
	if !utf8.ValidString(request.ContentText) || len(request.ContentText) == 0 || len(request.ContentText) > maxMessageContentBytes {
		return preparedMessageRequest{}, errors.New("message content is empty, invalid, or too large")
	}
	if request.ContentFormat != "text/plain" && request.ContentFormat != "text/markdown" {
		return preparedMessageRequest{}, errors.New("invalid message content format")
	}
	switch request.Importance {
	case "low", "normal", "high", "critical":
	default:
		return preparedMessageRequest{}, errors.New("invalid message importance")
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
	if request.OfflineAgents == "" {
		request.OfflineAgents = OfflineAgentsReject
	}
	if request.OfflineAgents != OfflineAgentsReject && request.OfflineAgents != OfflineAgentsInboxOnly {
		return preparedMessageRequest{}, errors.New("invalid offline-agent policy")
	}
	selector, err := canonicalJSONObject(request.SelectorProvenance, maxSelectorProvenance, false)
	if err != nil {
		return preparedMessageRequest{}, fmt.Errorf("invalid selector provenance: %w", err)
	}
	hasMethod := request.Method.ID != "" || request.Method.ContractVersion != 0 || len(request.Method.Arguments) != 0
	var arguments json.RawMessage
	if hasMethod {
		if len(request.Method.ID) < 3 || len(request.Method.ID) > 200 ||
			request.Method.ID != strings.ToLower(request.Method.ID) || !methodIDPattern.MatchString(request.Method.ID) {
			return preparedMessageRequest{}, errors.New("invalid delivery method ID")
		}
		if request.Method.ContractVersion <= 0 {
			return preparedMessageRequest{}, errors.New("delivery contract version must be positive")
		}
		arguments, err = canonicalJSONObject(request.Method.Arguments, maxMethodArguments, true)
		if err != nil {
			return preparedMessageRequest{}, fmt.Errorf("invalid delivery arguments: %w", err)
		}
	} else {
		arguments = nil
	}
	canonical := canonicalMessageRequest{
		ChannelID: request.ChannelID, RecipientIDs: recipients,
		ContentFormat: request.ContentFormat, ContentText: request.ContentText,
		Importance: request.Importance, ReplyToMessageID: request.ReplyToMessageID,
		Selector: selector, CorrelationID: request.CorrelationID,
		OfflineAgents: request.OfflineAgents, MethodID: request.Method.ID,
		ContractVersion: request.Method.ContractVersion, Arguments: arguments,
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return preparedMessageRequest{}, fmt.Errorf("canonicalize message request: %w", err)
	}
	return preparedMessageRequest{
		request: request, recipients: recipients, canonicalArguments: arguments,
		canonicalSelector: selector, digest: sha256.Sum256(encoded), hasMethod: hasMethod,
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
	err := tx.QueryRowContext(ctx, `SELECT role, acting_member_id, status
FROM logical_sessions
WHERE session_id = ? AND server_instance_id = ? AND expires_at_us > ?`,
		actor.SessionID, r.sessions.ServerInstanceID(), r.now().UnixMicro()).Scan(&role, &memberID, &status)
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
	if err != nil || member.Status != MemberActive {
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
	return member, nil
}

func (r *Repository) findMessageReplay(
	ctx context.Context,
	tx *sql.Tx,
	senderID, key string,
	digest [sha256.Size]byte,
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
	result, err := loadSendMessageResultTx(ctx, tx, messageID)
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
	result, err := loadSendMessageResultTx(ctx, tx, messageID)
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
	result, err := tx.ExecContext(ctx, `INSERT INTO durable_events(
event_id, event_type, schema_version, committed_at_us, actor_role, actor_member_id,
affected_entity_type, affected_entity_id, operation, idempotency_key, correlation_id, payload_json
) VALUES(?, 'message.accepted', 1, ?, ?, ?, 'message', ?, 'message.create', ?, ?, ?)`,
		eventID, committedAtUS, actor.Role, actor.MemberID, messageID,
		idempotencyKey, correlation, string(payload))
	if err != nil {
		return 0, fmt.Errorf("append message accepted event: %w", err)
	}
	sequence, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("read message accepted sequence: %w", err)
	}
	r.wroteEvent = true
	return sequence, nil
}
