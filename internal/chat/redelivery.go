package chat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
)

type preparedRedeliveryRequest struct {
	digest [sha256.Size]byte
}

type canonicalRedeliveryRequest struct {
	MessageID             string `json:"message_id"`
	RecipientMemberID     string `json:"recipient_member_id"`
	PredecessorDeliveryID string `json:"predecessor_delivery_id"`
	Priority              string `json:"priority"`
}

type redeliveryActor struct {
	kind      string
	memberID  string
	scope     string
	rateScope string
}

// RedeliverDelivery creates one explicit successor for a definite-no-effect
// failed delivery. It never changes the immutable message or recipient set.
func (r *Repository) RedeliverDelivery(
	ctx context.Context,
	actor Actor,
	messageID string,
	request RedeliveryRequest,
) (RedeliveryResult, error) {
	if request.Priority == "" {
		request.Priority = "normal"
	}
	prepared, err := prepareRedeliveryRequest(messageID, request)
	if err != nil {
		return RedeliveryResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.flushPendingTerminals(ctx); err != nil {
		return RedeliveryResult{}, err
	}

	var result RedeliveryResult
	err = r.withWrite(ctx, func(tx *sql.Tx) error {
		authorized, err := r.authorizeRedeliveryActorTx(ctx, tx, actor)
		if err != nil {
			return err
		}
		replayed, found, err := r.findRedeliveryReplay(
			ctx, tx, authorized.scope, request.IdempotencyKey, prepared.digest,
		)
		if err != nil {
			return err
		}
		if found {
			result = replayed
			result.Replayed = true
			return nil
		}

		var senderMemberID, channelID string
		if err := tx.QueryRowContext(ctx,
			"SELECT sender_member_id, channel_id FROM messages WHERE message_id = ?", messageID,
		).Scan(&senderMemberID, &channelID); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return fmt.Errorf("load redelivery message: %w", err)
		}
		if _, deleting := r.deletingChannels[channelID]; deleting {
			return ErrChannelBusy
		}
		var channelStatus string
		if err := tx.QueryRowContext(ctx, "SELECT status FROM channels WHERE channel_id=?", channelID).Scan(&channelStatus); err != nil {
			return err
		}
		if channelStatus != "active" {
			return ErrChannelArchived
		}
		if authorized.kind != "operator" && authorized.memberID != senderMemberID {
			return ErrForbidden
		}

		predecessor, _, err := loadDeliveryExecutionTx(ctx, tx, request.PredecessorDeliveryID)
		if err != nil {
			return err
		}
		if predecessor.MessageID != messageID || predecessor.RecipientMemberID != request.RecipientMemberID {
			return ErrDeliveryNotRedeliverable
		}
		if latest, found, err := r.loadSuccessorTailTx(ctx, tx, predecessor.ID); err != nil {
			return err
		} else if found {
			return &DeliveryNotLatestError{
				LatestID: latest.ID, LatestState: latest.State, LatestRevision: latest.Revision,
			}
		}
		if predecessor.State != DeliveryFailed {
			return ErrDeliveryNotRedeliverable
		}
		if err := r.enforceDeliveryChainLimit(ctx, tx, predecessor.ID); err != nil {
			return err
		}

		if err := requireActiveAgentMemberTx(ctx, tx, request.RecipientMemberID); err != nil {
			return err
		}
		recipient := onlineAgentRecipient{memberID: request.RecipientMemberID}
		if err := r.enforcePendingDeliveryLimits(ctx, tx, []onlineAgentRecipient{recipient}); err != nil {
			return err
		}
		if err := r.rates.chargeCreate(r.rateClock.Now(), authorized.rateScope); err != nil {
			return err
		}

		now := r.now().UnixMicro()
		dispatch, why, err := r.admissionConditionTx(ctx, tx, recipient.memberID, request.Priority)
		if err != nil {
			return err
		}
		var reasonJSON any
		if why != nil {
			data, err := json.Marshal(why)
			if err != nil {
				return err
			}
			reasonJSON = string(data)
		}
		deliveryID, err := r.generateID("del")
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO deliveries(
delivery_id, message_id, recipient_member_id, predecessor_delivery_id,
priority, state, dispatch_mode, pending_reason_json, created_at_us, updated_at_us
) VALUES(?, ?, ?, ?, ?, 'pending', ?, ?, ?, ?)`,
			deliveryID, messageID, request.RecipientMemberID, request.PredecessorDeliveryID,
			request.Priority, dispatch, reasonJSON, now, now)
		if err != nil {
			if latest, found, lookupErr := r.loadSuccessorTailTx(ctx, tx, predecessor.ID); lookupErr == nil && found {
				return &DeliveryNotLatestError{
					LatestID: latest.ID, LatestState: latest.State, LatestRevision: latest.Revision,
				}
			}
			return fmt.Errorf("insert redelivery successor: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO delivery_creation_sequences(delivery_id) VALUES(?)", deliveryID,
		); err != nil {
			return fmt.Errorf("insert redelivery creation sequence: %w", err)
		}
		revision := int64(1)
		if err := r.appendEvent(ctx, tx, actor,
			"delivery.created", "delivery", deliveryID, &revision, nil,
		); err != nil {
			return err
		}
		var actorMemberID any
		if authorized.kind == "member" {
			actorMemberID = authorized.memberID
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO idempotency_records(
project_id, actor_kind, actor_member_id, actor_scope, operation, idempotency_key,
request_digest_sha256, result_delivery_id, created_at_us
) VALUES(?, ?, ?, ?, 'delivery.redeliver', ?, ?, ?, ?)`,
			r.store.ProjectID(), authorized.kind, actorMemberID, authorized.scope,
			request.IdempotencyKey, prepared.digest[:], deliveryID, now); err != nil {
			return fmt.Errorf("record redelivery idempotency: %w", err)
		}
		result.Delivery, _, err = loadDeliveryExecutionTx(ctx, tx, deliveryID)
		return err
	})
	return result, err
}

func prepareRedeliveryRequest(messageID string, request RedeliveryRequest) (preparedRedeliveryRequest, error) {
	if err := identity.Validate(messageID, "msg"); err != nil {
		return preparedRedeliveryRequest{}, fmt.Errorf("%w: invalid message ID", ErrInvalidRequest)
	}
	if err := identity.Validate(request.RecipientMemberID, "mem"); err != nil {
		return preparedRedeliveryRequest{}, fmt.Errorf("%w: invalid recipient member ID", ErrInvalidRequest)
	}
	if err := identity.Validate(request.PredecessorDeliveryID, "del"); err != nil {
		return preparedRedeliveryRequest{}, fmt.Errorf("%w: invalid predecessor delivery ID", ErrInvalidRequest)
	}
	if err := validateIdempotencyKey(request.IdempotencyKey); err != nil {
		return preparedRedeliveryRequest{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if request.Priority != "normal" && request.Priority != "priority" {
		return preparedRedeliveryRequest{}, ErrInvalidRequest
	}
	encoded, err := json.Marshal(canonicalRedeliveryRequest{
		MessageID: messageID, RecipientMemberID: request.RecipientMemberID,
		PredecessorDeliveryID: request.PredecessorDeliveryID,
		Priority:              request.Priority,
	})
	if err != nil {
		return preparedRedeliveryRequest{}, fmt.Errorf("canonicalize redelivery request: %w", err)
	}
	return preparedRedeliveryRequest{
		digest: sha256.Sum256(encoded),
	}, nil
}

func (r *Repository) authorizeRedeliveryActorTx(
	ctx context.Context,
	tx *sql.Tx,
	actor Actor,
) (redeliveryActor, error) {
	if actor.SessionID == "" {
		return redeliveryActor{}, ErrForbidden
	}
	if _, terminal := r.pendingTerminals[actor.SessionID]; terminal {
		return redeliveryActor{}, ErrForbidden
	}
	var role string
	var memberID sql.NullString
	var status string
	err := tx.QueryRowContext(ctx, `SELECT role, acting_member_id, status
FROM logical_sessions
WHERE session_id = ? AND server_instance_id = ? AND expires_at_us > ?`,
		actor.SessionID, r.sessions.ServerInstanceID(), r.now().UnixMicro(),
	).Scan(&role, &memberID, &status)
	if errors.Is(err, sql.ErrNoRows) || err == nil && status != "active" {
		return redeliveryActor{}, ErrForbidden
	}
	if err != nil {
		return redeliveryActor{}, fmt.Errorf("authorize redelivery actor: %w", err)
	}
	if role != string(actor.Role) || memberID.String != actor.MemberID {
		return redeliveryActor{}, ErrForbidden
	}
	if actor.Role == session.RoleOperator {
		return redeliveryActor{kind: "operator", scope: "operator", rateScope: "operator"}, nil
	}
	if actor.Role != session.RoleAgent || actor.MemberID == "" {
		return redeliveryActor{}, ErrForbidden
	}
	var active, current, epochCurrent bool
	err = tx.QueryRowContext(ctx, `SELECT m.status = 'active', a.current_session_id = ?,
  coalesce(m.authority_epoch = (SELECT member_epoch FROM logical_sessions WHERE session_id = ?), 0)
FROM members m JOIN agent_members a ON a.member_id = m.member_id
WHERE m.member_id = ?`, actor.SessionID, actor.SessionID, actor.MemberID).Scan(&active, &current, &epochCurrent)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!active || !current) {
		return redeliveryActor{}, ErrSessionFence
	}
	if err == nil && !epochCurrent {
		return redeliveryActor{}, ErrMemberDismissed
	}
	if err != nil {
		return redeliveryActor{}, fmt.Errorf("authorize redelivery member fence: %w", err)
	}
	return redeliveryActor{
		kind: "member", memberID: actor.MemberID, scope: "member:" + actor.MemberID,
		rateScope: "member:" + actor.MemberID,
	}, nil
}

func (r *Repository) findRedeliveryReplay(
	ctx context.Context,
	tx *sql.Tx,
	actorScope, key string,
	digest [sha256.Size]byte,
) (RedeliveryResult, bool, error) {
	var storedDigest []byte
	var deliveryID string
	err := tx.QueryRowContext(ctx, `SELECT request_digest_sha256, result_delivery_id
FROM idempotency_records
WHERE project_id = ? AND actor_scope = ? AND operation = 'delivery.redeliver'
  AND idempotency_key = ?`, r.store.ProjectID(), actorScope, key,
	).Scan(&storedDigest, &deliveryID)
	if errors.Is(err, sql.ErrNoRows) {
		return RedeliveryResult{}, false, nil
	}
	if err != nil {
		return RedeliveryResult{}, false, fmt.Errorf("read redelivery idempotency: %w", err)
	}
	if !bytes.Equal(storedDigest, digest[:]) {
		return RedeliveryResult{}, false, ErrIdempotencyConflict
	}
	delivery, _, err := loadDeliveryExecutionTx(ctx, tx, deliveryID)
	return RedeliveryResult{Delivery: delivery}, true, err
}

func (r *Repository) loadSuccessorTailTx(
	ctx context.Context,
	tx *sql.Tx,
	predecessorID string,
) (Delivery, bool, error) {
	row := tx.QueryRowContext(ctx, `WITH RECURSIVE successors(delivery_id, depth) AS (
  SELECT delivery_id, 1 FROM deliveries WHERE predecessor_delivery_id = ?
  UNION ALL
  SELECT d.delivery_id, successors.depth + 1
  FROM deliveries d JOIN successors ON d.predecessor_delivery_id = successors.delivery_id
  WHERE successors.depth < ?
)
SELECT d.delivery_id, d.state, d.revision, s.depth,
       EXISTS(SELECT 1 FROM deliveries child WHERE child.predecessor_delivery_id = d.delivery_id)
FROM successors s
JOIN deliveries d ON d.delivery_id = s.delivery_id
ORDER BY s.depth DESC LIMIT 1`, predecessorID, r.limits.MaxDeliveriesPerChain)
	var delivery Delivery
	var depth int
	var hasMore bool
	err := row.Scan(&delivery.ID, &delivery.State, &delivery.Revision, &depth, &hasMore)
	if errors.Is(err, sql.ErrNoRows) {
		return Delivery{}, false, nil
	}
	if err != nil {
		return Delivery{}, false, fmt.Errorf("load latest delivery successor: %w", err)
	}
	if depth >= r.limits.MaxDeliveriesPerChain && hasMore {
		return Delivery{}, false, fmt.Errorf("%w: stored delivery chain exceeds configured bound %d",
			ErrInvariant, r.limits.MaxDeliveriesPerChain)
	}
	return delivery, true, nil
}

func (r *Repository) enforceDeliveryChainLimit(
	ctx context.Context,
	tx *sql.Tx,
	predecessorID string,
) error {
	var count int
	err := tx.QueryRowContext(ctx, `WITH RECURSIVE ancestors(delivery_id, predecessor_delivery_id, depth) AS (
  SELECT delivery_id, predecessor_delivery_id, 1 FROM deliveries WHERE delivery_id = ?
  UNION ALL
  SELECT d.delivery_id, d.predecessor_delivery_id, ancestors.depth + 1
  FROM deliveries d JOIN ancestors ON d.delivery_id = ancestors.predecessor_delivery_id
  WHERE ancestors.depth <= ?
)
SELECT count(*) FROM ancestors`, predecessorID, r.limits.MaxDeliveriesPerChain).Scan(&count)
	if err != nil {
		return fmt.Errorf("count delivery predecessor chain: %w", err)
	}
	if count >= r.limits.MaxDeliveriesPerChain {
		return fmt.Errorf("%w: maximum deliveries per predecessor chain is %d",
			ErrResourceLimit, r.limits.MaxDeliveriesPerChain)
	}
	return nil
}
