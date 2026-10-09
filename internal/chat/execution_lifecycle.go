package chat

import (
	"context"
	"database/sql"
	"fmt"
)

type deliveryTransitionRow struct {
	id       string
	revision int64
	state    DeliveryState
}

type sessionDeliveryResolution struct {
	at   int64
	code string
}

func (r *Repository) resolveExecutingDeliveriesBySession(
	ctx context.Context,
	tx *sql.Tx,
	sessionID string,
	now int64,
	code string,
	actor Actor,
) ([]string, error) {
	return r.resolveExecutingDeliveriesForSessions(ctx, tx,
		map[string]sessionDeliveryResolution{sessionID: {at: now, code: code}}, actor)
}

func (r *Repository) resolveExecutingDeliveriesForSessions(
	ctx context.Context,
	tx *sql.Tx,
	resolutions map[string]sessionDeliveryResolution,
	actor Actor,
) ([]string, error) {
	if len(resolutions) == 0 {
		return nil, nil
	}
	for _, resolution := range resolutions {
		if _, ok := lifecycleDeliverySummary(resolution.code); !ok {
			return nil, fmt.Errorf("%w: unsupported delivery lifecycle code %q", ErrInvariant, resolution.code)
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT delivery_id, revision, executing_session_id
FROM deliveries WHERE state = 'executing' ORDER BY delivery_id`)
	if err != nil {
		return nil, fmt.Errorf("list session executing deliveries: %w", err)
	}
	type value struct {
		deliveryTransitionRow
		sessionID string
	}
	var values []value
	for rows.Next() {
		var item value
		if err := rows.Scan(&item.id, &item.revision, &item.sessionID); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan session executing delivery: %w", err)
		}
		if _, selected := resolutions[item.sessionID]; selected {
			values = append(values, item)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate session executing deliveries: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close session executing deliveries: %w", err)
	}
	ids := make([]string, 0, len(values))
	for _, value := range values {
		resolution, ok := resolutions[value.sessionID]
		if !ok {
			return nil, fmt.Errorf("%w: missing session delivery resolution", ErrInvariant)
		}
		summary, _ := lifecycleDeliverySummary(resolution.code)
		updated, err := tx.ExecContext(ctx, `UPDATE deliveries SET
state = 'outcome_unknown', revision = revision + 1,
updated_at_us = max(?, updated_at_us, created_at_us),
terminal_at_us = max(?, started_at_us, created_at_us),
terminal_code = ?, terminal_summary = ?
WHERE delivery_id = ? AND state = 'executing' AND revision = ?
  AND executing_session_id = ?`, resolution.at, resolution.at,
			resolution.code, summary, value.id, value.revision, value.sessionID)
		if err != nil {
			return nil, fmt.Errorf("resolve session executing delivery: %w", err)
		}
		if err := requireOneRow(updated); err != nil {
			return nil, err
		}
		revision := value.revision + 1
		if err := r.appendEvent(ctx, tx, actor, "delivery.outcome_unknown",
			"delivery", value.id, &revision, nil); err != nil {
			return nil, err
		}
		ids = append(ids, value.id)
	}
	return ids, r.closeResolvedInputsTx(ctx, tx)
}

func (r *Repository) resolveExecutingDeliveriesQuery(
	ctx context.Context,
	tx *sql.Tx,
	now int64,
	code string,
	actor Actor,
	query string,
	args ...any,
) ([]string, error) {
	summary, ok := lifecycleDeliverySummary(code)
	if !ok {
		return nil, fmt.Errorf("%w: unsupported delivery lifecycle code %q", ErrInvariant, code)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list executing deliveries: %w", err)
	}
	var values []deliveryTransitionRow
	for rows.Next() {
		var value deliveryTransitionRow
		if err := rows.Scan(&value.id, &value.revision); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan executing delivery: %w", err)
		}
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate executing deliveries: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close executing deliveries: %w", err)
	}
	ids := make([]string, 0, len(values))
	for _, value := range values {
		updated, err := tx.ExecContext(ctx, `UPDATE deliveries SET
state = 'outcome_unknown', revision = revision + 1,
updated_at_us = max(?, updated_at_us, created_at_us),
terminal_at_us = max(?, started_at_us, created_at_us),
terminal_code = ?, terminal_summary = ?
WHERE delivery_id = ? AND state = 'executing' AND revision = ?`,
			now, now, code, summary, value.id, value.revision)
		if err != nil {
			return nil, fmt.Errorf("resolve executing delivery: %w", err)
		}
		if err := requireOneRow(updated); err != nil {
			return nil, err
		}
		revision := value.revision + 1
		if err := r.appendEvent(ctx, tx, actor, "delivery.outcome_unknown",
			"delivery", value.id, &revision, nil); err != nil {
			return nil, err
		}
		ids = append(ids, value.id)
	}
	return ids, r.closeResolvedInputsTx(ctx, tx)
}

// affectedDelivery is one delivery a dismissal resolved, as P1 resolved it.
type affectedDelivery struct {
	id      string
	outcome string // cancelled | outcome_unknown
}

// resolveDismissedDeliveries ends every delivery to a dismissed member: queued
// ones are cancelled and executing ones become outcome_unknown. P2 maps
// exactly these (recorded per dismissal) to recipient_dismissed.
func (r *Repository) resolveDismissedDeliveries(
	ctx context.Context,
	tx *sql.Tx,
	memberID string,
	now int64,
	actor Actor,
) ([]affectedDelivery, error) {
	rows, err := tx.QueryContext(ctx, `SELECT delivery_id, revision, state
FROM deliveries WHERE recipient_member_id = ? AND state IN ('pending', 'executing')
ORDER BY delivery_id`, memberID)
	if err != nil {
		return nil, fmt.Errorf("list dismissed deliveries: %w", err)
	}
	var values []deliveryTransitionRow
	for rows.Next() {
		var value deliveryTransitionRow
		if err := rows.Scan(&value.id, &value.revision, &value.state); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan dismissed delivery: %w", err)
		}
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate dismissed deliveries: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close dismissed deliveries: %w", err)
	}
	affected := make([]affectedDelivery, 0, len(values))
	for _, value := range values {
		var state DeliveryState
		var eventType, summary string
		switch value.state {
		case DeliveryPending:
			state = DeliveryCancelled
			eventType = "delivery.cancelled"
			summary = "recipient was dismissed before execution"
		case DeliveryExecuting:
			state = DeliveryOutcomeUnknown
			eventType = "delivery.outcome_unknown"
			summary = "recipient was dismissed after execution began"
		default:
			return nil, fmt.Errorf("%w: unexpected dismissed delivery state %q", ErrInvariant, value.state)
		}
		updated, err := tx.ExecContext(ctx, `UPDATE deliveries SET
state = ?, revision = revision + 1,
updated_at_us = max(?, updated_at_us, created_at_us),
terminal_at_us = max(?, coalesce(started_at_us, created_at_us), created_at_us),
terminal_code = 'member_dismissed', terminal_summary = ?
WHERE delivery_id = ? AND state = ? AND revision = ?`,
			state, now, now, summary, value.id, value.state, value.revision)
		if err != nil {
			return nil, fmt.Errorf("resolve dismissed delivery: %w", err)
		}
		if err := requireOneRow(updated); err != nil {
			return nil, err
		}
		revision := value.revision + 1
		if err := r.appendEvent(ctx, tx, actor, eventType,
			"delivery", value.id, &revision, nil); err != nil {
			return nil, err
		}
		affected = append(affected, affectedDelivery{id: value.id, outcome: string(state)})
	}
	return affected, r.closeResolvedInputsTx(ctx, tx)
}

func lifecycleDeliverySummary(code string) (string, bool) {
	switch code {
	case "client_closed":
		return "agent session closed after execution began", true
	case "lease_expired":
		return "agent session lease expired after execution began", true
	case "session_revoked":
		return "agent session was revoked after execution began", true
	case "session_replaced":
		return "agent session was replaced after execution began", true
	case "session_detached":
		return "agent session was detached after execution began", true
	case "server_shutdown":
		return "server shut down after execution began", true
	case "server_restart":
		return "server restarted after execution began", true
	default:
		return "", false
	}
}
