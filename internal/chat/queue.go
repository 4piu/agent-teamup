package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
)

func (r *Repository) ClearQueue(ctx context.Context, actor Actor, memberID, key string) (ClearQueueResult, error) {
	if identity.Validate(memberID, "mem") != nil {
		return ClearQueueResult{}, ErrInvalidRequest
	}
	if err := validateIdempotencyKey(key); err != nil {
		return ClearQueueResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var result ClearQueueResult
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if actor.Role != session.RoleOperator {
			return ErrForbidden
		}
		if err := r.authorizeRoomAdmin(ctx, tx, actor, true); err != nil {
			return err
		}
		if err := requireActiveAgentMemberTx(ctx, tx, memberID); err != nil {
			return err
		}
		scope := "operator"
		var selectedMember, saved string
		err := tx.QueryRowContext(ctx, "SELECT member_id,result_json FROM queue_clear_results WHERE actor_scope=? AND idempotency_key=?", scope, key).Scan(&selectedMember, &saved)
		if err == nil {
			if selectedMember != memberID {
				return ErrIdempotencyConflict
			}
			if err := json.Unmarshal([]byte(saved), &result); err != nil {
				return err
			}
			result.Replayed = true
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		result = ClearQueueResult{MemberID: memberID, CancelledDeliveryIDs: []string{}}
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM deliveries WHERE recipient_member_id=? AND state='executing'", memberID).Scan(&result.ExcludedExecutingCount); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, "SELECT delivery_id,revision FROM deliveries WHERE recipient_member_id=? AND state='pending' ORDER BY created_at_us,delivery_id", memberID)
		if err != nil {
			return err
		}
		var selected []deliveryTransitionRow
		for rows.Next() {
			var row deliveryTransitionRow
			if err := rows.Scan(&row.id, &row.revision); err != nil {
				rows.Close()
				return err
			}
			selected = append(selected, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		now := r.now().UnixMicro()
		for _, row := range selected {
			if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET state='cancelled',revision=revision+1,updated_at_us=max(?,updated_at_us),terminal_at_us=max(?,created_at_us),terminal_code='queue_cleared',terminal_summary='Pending input was cleared before native execution.' WHERE delivery_id=? AND state='pending'`, now, now, row.id); err != nil {
				return err
			}
			revision := row.revision + 1
			if err := r.appendEvent(ctx, tx, actor, "delivery.cancelled", "delivery", row.id, &revision, nil); err != nil {
				return err
			}
			result.CancelledDeliveryIDs = append(result.CancelledDeliveryIDs, row.id)
		}
		result.CancelledCount = len(result.CancelledDeliveryIDs)
		data, err := json.Marshal(result)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO queue_clear_results(actor_scope,idempotency_key,member_id,result_json) VALUES(?,?,?,?)", scope, key, memberID, string(data))
		return err
	})
	return result, err
}

// WaitSendMessage shares one overall deadline for every recipient and only
// waits for native acceptance receipts. The admitted message is never undone.
func (r *Repository) WaitSendMessage(ctx context.Context, actor Actor, result SendMessageResult, budget time.Duration) (SendMessageResult, error) {
	if budget <= 0 {
		budget = r.sendWaitTimeout
	}
	// Subscribe before the first state read, so a racing receipt cannot be lost.
	registration, err := r.RegisterExternalLive("send:" + result.Message.ID)
	if err != nil {
		return result, err
	}
	defer r.UnregisterLive(registration)
	timer := time.NewTimer(budget)
	defer timer.Stop()
	for {
		projected, unresolved, err := r.refreshSendResult(ctx, result, false)
		if err != nil {
			return result, err
		}
		result = projected
		if !unresolved {
			return result, nil
		}
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-registration.DurableWake():
		case <-registration.Done():
			return result, ErrLiveSessionEnded
		case <-timer.C:
			projected, _, err := r.refreshSendResult(ctx, result, true)
			return projected, err
		}
	}
}
func (r *Repository) refreshSendResult(ctx context.Context, result SendMessageResult, deadline bool) (SendMessageResult, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	unresolved := false
	err := r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		if deadline {
			why, _ := json.Marshal(reason("send_wait_ended", "Send wait ended before native input started; message remains queued."))
			if _, err := tx.ExecContext(ctx, "UPDATE deliveries SET dispatch_mode='deferred',pending_reason_json=? WHERE message_id=? AND state='pending' AND dispatch_mode='live'", string(why), result.Message.ID); err != nil {
				return err
			}
		}
		if err := r.projectSendResultTx(ctx, tx, &result); err != nil {
			return err
		}
		if !deadline {
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deliveries WHERE message_id=? AND (state='executing' OR (state='pending' AND dispatch_mode='live')))`, result.Message.ID).Scan(&unresolved); err != nil {
				return err
			}
		}
		return nil
	})
	return result, unresolved, err
}
