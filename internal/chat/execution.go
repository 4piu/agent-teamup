package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/session"
)

const maxDeliveryResultBytes = 32 << 10

// StartDelivery is a removed per-row operation. Native submissions require
// a durable grouped input, even when that input contains a single message.
func (r *Repository) StartDelivery(context.Context, session.Credential, string, StartDeliveryRequest) (StartDeliveryResult, error) {
	return StartDeliveryResult{}, fmt.Errorf("%w: use delivery inputs", ErrInvalidRequest)
}

// FinishDelivery cannot provide an input receipt and therefore rejects.
func (r *Repository) FinishDelivery(context.Context, session.Credential, string, FinishDeliveryRequest) (FinishDeliveryResult, error) {
	return FinishDeliveryResult{}, fmt.Errorf("%w: use delivery inputs", ErrInvalidRequest)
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
