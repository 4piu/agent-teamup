package chat

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
)

const maxDeliveryResultBytes = 32 << 10

type executionContract struct {
	sessionID string
	method    compiledAgentMethod
}

// StartDelivery is the commit-before-effect gate. An execute disposition is
// returned only after the durable executing transition and its event commit.
func (r *Repository) StartDelivery(
	ctx context.Context,
	credential session.Credential,
	deliveryID string,
	request StartDeliveryRequest,
) (StartDeliveryResult, error) {
	if err := identity.Validate(deliveryID, "del"); err != nil {
		return StartDeliveryResult{}, fmt.Errorf("%w: invalid delivery ID", ErrInvalidRequest)
	}
	if request.ExpectedRevision < 1 {
		return StartDeliveryResult{}, fmt.Errorf("%w: expected revision must be positive", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	snapshot, err := r.lookupSessionLocked(ctx, credential)
	if err != nil {
		return StartDeliveryResult{}, err
	}
	if snapshot.Role != session.RoleAgent || snapshot.ActingMemberID == "" {
		return StartDeliveryResult{}, ErrForbidden
	}

	var result StartDeliveryResult
	var captured *compiledAgentMethod
	err = r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeDeliveryAgentTx(ctx, tx, snapshot); err != nil {
			return err
		}
		delivery, executingSessionID, err := loadDeliveryExecutionTx(ctx, tx, deliveryID)
		if err != nil {
			return err
		}
		var channelID string
		if err := tx.QueryRowContext(ctx, "SELECT channel_id FROM messages WHERE message_id = ?", delivery.MessageID).Scan(&channelID); err != nil {
			return fmt.Errorf("load delivery channel: %w", err)
		}
		if _, deleting := r.deletingChannels[channelID]; deleting {
			return ErrChannelBusy
		}
		if delivery.RecipientMemberID != snapshot.ActingMemberID {
			return ErrForbidden
		}
		if delivery.Revision != request.ExpectedRevision {
			return ErrStaleRevision
		}
		if delivery.State != DeliveryPending || executingSessionID != "" {
			return ErrDeliveryAlreadyStarted
		}
		if err := rejectManagedFenceTx(ctx, tx, delivery.RecipientMemberID); err != nil {
			return err
		}
		var successor bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
SELECT 1 FROM deliveries WHERE predecessor_delivery_id = ?)`, delivery.ID).Scan(&successor); err != nil {
			return fmt.Errorf("check delivery successor: %w", err)
		}
		if successor {
			return ErrDeliveryAlreadyStarted
		}

		contract, supported := r.live.currentMethodContract(
			delivery.RecipientMemberID, snapshot.ID, delivery.MethodID,
			delivery.ContractVersion, r.now(),
		)
		if supported {
			_, validationErr := validateContractObject(
				delivery.Arguments, contract.method.MaximumArgumentsBytes, contract.arguments,
			)
			supported = validationErr == nil
		}
		if supported {
			if err := r.enforceExecutingDeliveryLimits(ctx, tx, delivery.RecipientMemberID); err != nil {
				return err
			}
		}
		if err := r.rates.chargeCommand(r.rateClock.Now(), snapshot.ActingMemberID); err != nil {
			return err
		}
		if !supported {
			now := r.now().UnixMicro()
			updated, err := tx.ExecContext(ctx, `UPDATE deliveries SET
state = 'failed', revision = revision + 1,
updated_at_us = max(?, updated_at_us, created_at_us),
terminal_at_us = max(?, created_at_us),
terminal_code = 'method_unavailable',
terminal_summary = 'method is not currently supported by the recipient session'
WHERE delivery_id = ? AND state = 'pending' AND revision = ?`,
				now, now, delivery.ID, request.ExpectedRevision)
			if err != nil {
				return fmt.Errorf("terminalize unsupported delivery: %w", err)
			}
			if err := requireOneRow(updated); err != nil {
				return err
			}
			revision := request.ExpectedRevision + 1
			if err := r.appendEvent(ctx, tx, ActorFromSession(snapshot),
				"delivery.failed", "delivery", delivery.ID, &revision, nil); err != nil {
				return err
			}
			result.Delivery, _, err = loadDeliveryExecutionTx(ctx, tx, delivery.ID)
			result.Disposition = StartDeliveryTerminal
			return err
		}
		now := r.now().UnixMicro()
		updated, err := tx.ExecContext(ctx, `UPDATE deliveries SET
state = 'executing', revision = revision + 1,
executing_session_id = ?, started_at_us = max(?, created_at_us),
updated_at_us = max(?, updated_at_us, created_at_us)
WHERE delivery_id = ? AND state = 'pending' AND revision = ?`,
			snapshot.ID, now, now, delivery.ID, request.ExpectedRevision)
		if err != nil {
			return fmt.Errorf("start delivery: %w", err)
		}
		if err := requireOneRow(updated); err != nil {
			return err
		}
		revision := request.ExpectedRevision + 1
		if err := r.appendEvent(ctx, tx, ActorFromSession(snapshot),
			"delivery.executing", "delivery", delivery.ID, &revision, nil); err != nil {
			return err
		}
		result.Delivery, _, err = loadDeliveryExecutionTx(ctx, tx, delivery.ID)
		if err != nil {
			return err
		}
		message, err := loadMessage(ctx, tx, delivery.MessageID)
		if err != nil {
			return err
		}
		result.Message = &message
		result.Disposition = StartDeliveryExecute
		copy := cloneCompiledAgentMethod(contract)
		captured = &copy
		return nil
	})
	if err != nil {
		return StartDeliveryResult{}, err
	}
	if captured != nil {
		r.executionContracts[deliveryID] = executionContract{
			sessionID: snapshot.ID,
			method:    *captured,
		}
	}
	return result, nil
}

// FinishDelivery records the executing connector's terminal assertion. It
// validates any result against the immutable contract captured at start.
func (r *Repository) FinishDelivery(
	ctx context.Context,
	credential session.Credential,
	deliveryID string,
	request FinishDeliveryRequest,
) (FinishDeliveryResult, error) {
	if err := identity.Validate(deliveryID, "del"); err != nil {
		return FinishDeliveryResult{}, fmt.Errorf("%w: invalid delivery ID", ErrInvalidRequest)
	}
	canonicalResult, err := prepareFinishDeliveryRequest(request)
	if err != nil {
		return FinishDeliveryResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	snapshot, err := r.lookupSessionLocked(ctx, credential)
	if err != nil {
		return FinishDeliveryResult{}, err
	}
	if snapshot.Role != session.RoleAgent || snapshot.ActingMemberID == "" {
		return FinishDeliveryResult{}, ErrForbidden
	}

	var result FinishDeliveryResult
	err = r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeDeliveryAgentTx(ctx, tx, snapshot); err != nil {
			return err
		}
		delivery, executingSessionID, err := loadDeliveryExecutionTx(ctx, tx, deliveryID)
		if err != nil {
			return err
		}
		if delivery.RecipientMemberID != snapshot.ActingMemberID {
			return ErrForbidden
		}
		if executingSessionID == snapshot.ID && delivery.Revision == request.ExpectedRevision+1 &&
			isTerminalDeliveryState(delivery.State) {
			if finishReplayMatches(delivery, request, canonicalResult) {
				result = FinishDeliveryResult{Delivery: delivery, Replayed: true}
				return nil
			}
			return ErrDeliveryAlreadyStarted
		}
		if delivery.Revision != request.ExpectedRevision {
			return ErrStaleRevision
		}
		if delivery.State != DeliveryExecuting {
			return ErrDeliveryAlreadyStarted
		}
		if executingSessionID != snapshot.ID {
			return ErrSessionFence
		}
		contract, ok := r.executionContracts[delivery.ID]
		if !ok || contract.sessionID != snapshot.ID {
			return fmt.Errorf("%w: executing delivery contract is unavailable", ErrInvariant)
		}
		if canonicalResult != nil {
			if contract.method.result == nil {
				return fmt.Errorf("%w: method does not define a result schema", ErrInvalidRequest)
			}
			if _, err := validateContractObject(
				canonicalResult, maxDeliveryResultBytes, contract.method.result,
			); err != nil {
				return fmt.Errorf("%w: result does not satisfy the captured method contract: %v", ErrInvalidRequest, err)
			}
		}
		if err := r.rates.chargeCommand(r.rateClock.Now(), snapshot.ActingMemberID); err != nil {
			return err
		}
		var storedResult any
		if canonicalResult != nil {
			storedResult = string(canonicalResult)
		}
		now := r.now().UnixMicro()
		updated, err := tx.ExecContext(ctx, `UPDATE deliveries SET
state = ?, revision = revision + 1,
updated_at_us = max(?, updated_at_us, created_at_us),
terminal_at_us = max(?, started_at_us, created_at_us),
terminal_code = ?, terminal_summary = ?, result_json = ?
WHERE delivery_id = ? AND state = 'executing' AND revision = ?
  AND executing_session_id = ?`, request.Outcome, now, now,
			request.Code, request.Summary, storedResult, delivery.ID,
			request.ExpectedRevision, snapshot.ID)
		if err != nil {
			return fmt.Errorf("finish delivery: %w", err)
		}
		if err := requireOneRow(updated); err != nil {
			return err
		}
		revision := request.ExpectedRevision + 1
		if err := r.appendEvent(ctx, tx, ActorFromSession(snapshot),
			"delivery."+string(request.Outcome), "delivery", delivery.ID, &revision, nil); err != nil {
			return err
		}
		result.Delivery, _, err = loadDeliveryExecutionTx(ctx, tx, delivery.ID)
		return err
	})
	if err != nil {
		return FinishDeliveryResult{}, err
	}
	if !result.Replayed {
		delete(r.executionContracts, deliveryID)
	}
	return result, nil
}

func prepareFinishDeliveryRequest(request FinishDeliveryRequest) (json.RawMessage, error) {
	if request.ExpectedRevision < 1 {
		return nil, fmt.Errorf("%w: expected revision must be positive", ErrInvalidRequest)
	}
	switch request.Outcome {
	case DeliverySucceeded, DeliveryFailed, DeliveryOutcomeUnknown:
	default:
		return nil, fmt.Errorf("%w: invalid delivery outcome", ErrInvalidRequest)
	}
	if !reasonCodePattern.MatchString(request.Code) {
		return nil, fmt.Errorf("%w: invalid delivery terminal code", ErrInvalidRequest)
	}
	if !validBoundedText(request.Summary, maxAgentDiagnosticBytes, true) {
		return nil, fmt.Errorf("%w: invalid delivery terminal summary", ErrInvalidRequest)
	}
	if request.Result == nil || len(request.Result) == 0 {
		return nil, nil
	}
	result, err := canonicalJSONObject(request.Result, maxDeliveryResultBytes, false)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid delivery result: %v", ErrInvalidRequest, err)
	}
	if len(result) > maxDeliveryResultBytes {
		return nil, fmt.Errorf("%w: delivery result exceeds %d bytes", ErrInvalidRequest, maxDeliveryResultBytes)
	}
	if _, err := decodeBoundedJSON(result, true); err != nil {
		return nil, fmt.Errorf("%w: invalid delivery result: %v", ErrInvalidRequest, err)
	}
	return result, nil
}

func (r *Repository) authorizeDeliveryAgentTx(
	ctx context.Context,
	tx *sql.Tx,
	snapshot session.Session,
) error {
	var valid bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
SELECT 1 FROM logical_sessions s
JOIN members m ON m.member_id = s.acting_member_id
JOIN agent_members a ON a.member_id = m.member_id
WHERE s.session_id = ? AND s.server_instance_id = ? AND s.role = 'agent'
  AND s.acting_member_id = ? AND s.status = 'active' AND s.expires_at_us > ?
  AND m.status = 'active' AND a.current_session_id = s.session_id
)`, snapshot.ID, r.sessions.ServerInstanceID(), snapshot.ActingMemberID,
		r.now().UnixMicro()).Scan(&valid)
	if err != nil {
		return fmt.Errorf("authorize delivery agent: %w", err)
	}
	if !valid {
		return ErrSessionFence
	}
	return nil
}

func (r *Repository) enforceExecutingDeliveryLimits(
	ctx context.Context,
	tx *sql.Tx,
	recipientMemberID string,
) error {
	var project, recipient int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM deliveries WHERE state = 'executing'").Scan(&project); err != nil {
		return fmt.Errorf("count project executing deliveries: %w", err)
	}
	if project >= r.limits.MaxExecutingDeliveriesPerProject {
		return fmt.Errorf("%w: maximum project executing deliveries is %d",
			ErrResourceLimit, r.limits.MaxExecutingDeliveriesPerProject)
	}
	if len(r.executionContracts) >= r.limits.MaxExecutingDeliveriesPerProject {
		return fmt.Errorf("%w: execution contract cache reached its %d-entry bound",
			ErrResourceLimit, r.limits.MaxExecutingDeliveriesPerProject)
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM deliveries
WHERE recipient_member_id = ? AND state = 'executing'`, recipientMemberID).Scan(&recipient); err != nil {
		return fmt.Errorf("count recipient executing deliveries: %w", err)
	}
	if recipient >= r.limits.MaxExecutingDeliveriesPerRecipient {
		return fmt.Errorf("%w: member %s has the maximum %d executing deliveries",
			ErrResourceLimit, recipientMemberID, r.limits.MaxExecutingDeliveriesPerRecipient)
	}
	return nil
}

func loadDeliveryExecutionTx(
	ctx context.Context,
	tx *sql.Tx,
	deliveryID string,
) (Delivery, string, error) {
	delivery, err := scanDelivery(tx.QueryRowContext(ctx, deliverySelect+" WHERE d.delivery_id = ?", deliveryID))
	if errors.Is(err, sql.ErrNoRows) {
		return Delivery{}, "", ErrNotFound
	}
	if err != nil {
		return Delivery{}, "", fmt.Errorf("load delivery execution state: %w", err)
	}
	var executingSession sql.NullString
	if err := tx.QueryRowContext(ctx,
		"SELECT executing_session_id FROM deliveries WHERE delivery_id = ?", deliveryID,
	).Scan(&executingSession); err != nil {
		return Delivery{}, "", fmt.Errorf("load executing session: %w", err)
	}
	return delivery, executingSession.String, nil
}

func finishReplayMatches(
	delivery Delivery,
	request FinishDeliveryRequest,
	canonicalResult json.RawMessage,
) bool {
	if delivery.State != request.Outcome || delivery.TerminalCode != request.Code ||
		delivery.TerminalSummary != request.Summary {
		return false
	}
	return bytes.Equal(delivery.Result, canonicalResult)
}

func isTerminalDeliveryState(state DeliveryState) bool {
	switch state {
	case DeliverySucceeded, DeliveryFailed, DeliveryOutcomeUnknown, DeliveryCancelled:
		return true
	default:
		return false
	}
}

func requireOneRow(result sql.Result) error {
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrConflict
	}
	return nil
}
