package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/4piu/agent-teamup/internal/identity"
)

const (
	defaultDeliveryLimit = 50
	maxDeliveryLimit     = 100
)

// GetDelivery returns the public-safe durable delivery resource. Transport
// authentication remains in the HTTP layer, as with ordinary message reads.
func (r *Repository) GetDelivery(ctx context.Context, deliveryID string) (Delivery, error) {
	if err := identity.Validate(deliveryID, "del"); err != nil {
		return Delivery{}, fmt.Errorf("%w: invalid delivery ID", ErrInvalidRequest)
	}
	row := r.store.DB().QueryRowContext(ctx, deliverySelect+" WHERE d.delivery_id = ?", deliveryID)
	delivery, err := scanDelivery(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Delivery{}, ErrNotFound
	}
	if err != nil {
		return Delivery{}, fmt.Errorf("get delivery: %w", err)
	}
	return delivery, nil
}

// ListDeliveries returns a current-state view ordered by an immutable numeric
// creation cursor. State changes are recovered through durable events rather
// than by treating this mutable filtered view as an event ledger.
func (r *Repository) ListDeliveries(ctx context.Context, filter DeliveryFilter) (DeliveryPage, error) {
	if filter.AfterCreationSequence < 0 {
		return DeliveryPage{}, fmt.Errorf("%w: delivery creation cursor cannot be negative", ErrInvalidRequest)
	}
	if filter.Limit == 0 {
		filter.Limit = defaultDeliveryLimit
	}
	if filter.Limit < 1 || filter.Limit > maxDeliveryLimit {
		return DeliveryPage{}, fmt.Errorf("%w: delivery limit must be between 1 and %d", ErrInvalidRequest, maxDeliveryLimit)
	}
	if filter.MessageID != "" {
		if err := identity.Validate(filter.MessageID, "msg"); err != nil {
			return DeliveryPage{}, fmt.Errorf("%w: invalid message ID filter", ErrInvalidRequest)
		}
	}
	if filter.RecipientMemberID != "" {
		if err := identity.Validate(filter.RecipientMemberID, "mem"); err != nil {
			return DeliveryPage{}, fmt.Errorf("%w: invalid recipient member ID filter", ErrInvalidRequest)
		}
	}
	if filter.State != "" && !validDeliveryState(filter.State) {
		return DeliveryPage{}, fmt.Errorf("%w: invalid delivery state filter", ErrInvalidRequest)
	}

	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return DeliveryPage{}, fmt.Errorf("begin delivery list read: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	var watermark int64
	if err := tx.QueryRowContext(ctx,
		"SELECT coalesce((SELECT seq FROM sqlite_sequence WHERE name = 'delivery_creation_sequences'), 0)",
	).Scan(&watermark); err != nil {
		return DeliveryPage{}, fmt.Errorf("read delivery creation watermark: %w", err)
	}
	if filter.AfterCreationSequence > watermark {
		return DeliveryPage{}, fmt.Errorf("%w: delivery creation cursor exceeds current watermark", ErrInvalidRequest)
	}
	if r.deliveryListAfterWatermark != nil {
		r.deliveryListAfterWatermark()
	}

	query := deliverySelect + " WHERE cs.sequence > ? AND cs.sequence <= ?"
	args := []any{filter.AfterCreationSequence, watermark}
	if filter.MessageID != "" {
		query += " AND d.message_id = ?"
		args = append(args, filter.MessageID)
	}
	if filter.RecipientMemberID != "" {
		query += " AND d.recipient_member_id = ?"
		args = append(args, filter.RecipientMemberID)
	}
	if filter.State != "" {
		query += " AND d.state = ?"
		args = append(args, filter.State)
	}
	query += " ORDER BY cs.sequence LIMIT ?"
	args = append(args, filter.Limit+1)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return DeliveryPage{}, fmt.Errorf("list deliveries: %w", err)
	}
	values := make([]Delivery, 0, filter.Limit+1)
	for rows.Next() {
		value, err := scanDelivery(rows)
		if err != nil {
			return DeliveryPage{}, fmt.Errorf("scan delivery list: %w", err)
		}
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return DeliveryPage{}, fmt.Errorf("list deliveries: %w", err)
	}
	if err := rows.Close(); err != nil {
		return DeliveryPage{}, fmt.Errorf("close delivery list: %w", err)
	}
	page := DeliveryPage{
		Deliveries:              values,
		ThroughCreationSequence: watermark,
	}
	if len(page.Deliveries) > filter.Limit {
		page.Deliveries = page.Deliveries[:filter.Limit]
		cursor := page.Deliveries[len(page.Deliveries)-1].CreationSequence
		page.NextAfterCreationSequence = &cursor
	}
	if err := tx.Commit(); err != nil {
		return DeliveryPage{}, fmt.Errorf("commit delivery list read: %w", err)
	}
	return page, nil
}

func validDeliveryState(state DeliveryState) bool {
	switch state {
	case DeliveryPending, DeliveryExecuting, DeliverySucceeded, DeliveryFailed,
		DeliveryOutcomeUnknown, DeliveryCancelled:
		return true
	default:
		return false
	}
}

const deliverySelect = `SELECT d.delivery_id, cs.sequence, d.message_id,
d.recipient_member_id, d.predecessor_delivery_id, d.priority,
d.pending_reason_json, d.state, d.revision,
d.created_at_us, d.updated_at_us, d.started_at_us, d.terminal_at_us,
d.terminal_code, d.terminal_summary, d.result_json
FROM deliveries d
JOIN delivery_creation_sequences cs ON cs.delivery_id = d.delivery_id
JOIN messages m ON m.message_id = d.message_id`

func scanDelivery(row rowScanner) (Delivery, error) {
	var value Delivery
	var predecessor, terminalCode, terminalSummary, result sql.NullString
	var pendingReason sql.NullString
	var state string
	var createdAt, updatedAt int64
	var startedAt, terminalAt sql.NullInt64
	if err := row.Scan(
		&value.ID, &value.CreationSequence, &value.MessageID,
		&value.RecipientMemberID, &predecessor, &value.Priority,
		&pendingReason, &state, &value.Revision,
		&createdAt, &updatedAt, &startedAt, &terminalAt,
		&terminalCode, &terminalSummary, &result,
	); err != nil {
		return Delivery{}, err
	}
	value.PredecessorDeliveryID = predecessor.String
	if pendingReason.Valid {
		if err := json.Unmarshal([]byte(pendingReason.String), &value.Reason); err != nil {
			return Delivery{}, err
		}
	}
	value.State = DeliveryState(state)
	if !validDeliveryState(value.State) {
		return Delivery{}, fmt.Errorf("%w: invalid stored delivery state %q", ErrInvariant, state)
	}
	value.CreatedAt = fromUnixMicro(createdAt)
	value.UpdatedAt = fromUnixMicro(updatedAt)
	if startedAt.Valid {
		value.StartedAt = fromUnixMicro(startedAt.Int64)
	}
	if terminalAt.Valid {
		value.TerminalAt = fromUnixMicro(terminalAt.Int64)
	}
	value.TerminalCode = terminalCode.String
	value.TerminalSummary = terminalSummary.String
	if value.TerminalCode != "" && value.State != DeliverySucceeded {
		value.Reason = reason(value.TerminalCode, value.TerminalSummary)
	}
	if result.Valid {
		value.Result = []byte(result.String)
	}
	return value, nil
}
