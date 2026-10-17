package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

var ErrBindingRetired = errors.New("binding is retired")

// BindingRetirement keeps the first fence time, including when registration
// never committed. The current owner is returned separately, not frozen.
type BindingRetirement struct {
	BindingID        string    `json:"binding_id"`
	MemberID         *string   `json:"member_id"`
	MemberEpoch      *int64    `json:"member_epoch"`
	RetiredAt        time.Time `json:"retired_at"`
	RetirementReason string    `json:"retirement_reason"`
}

type BindingRetirementResult struct {
	Binding      BindingRetirement    `json:"binding"`
	ControlOwner *ManagedControlOwner `json:"control_owner"`
	Replayed     bool                 `json:"replayed"`
}

// requireUnretiredBindingTx must run before registration, claim or attach,
// under the same SQLite writer as the effect's authority check.
func requireUnretiredBindingTx(ctx context.Context, tx *sql.Tx, serviceID, bindingID string) error {
	var owner string
	err := tx.QueryRowContext(ctx, `SELECT service_id FROM worker_binding_tombstones WHERE binding_id = ?
UNION ALL SELECT coalesce(service_id, '') FROM worker_bindings WHERE binding_id = ? AND retired_at_us IS NOT NULL`,
		bindingID, bindingID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read binding retirement: %w", err)
	}
	if owner != serviceID {
		return ErrForbidden
	}
	return ErrBindingRetired
}

// RetireServiceBinding permanently fences this ID's ordinary effects. An
// absent binding is tombstoned, so a delayed registration cannot revive it.
func (r *Repository) RetireServiceBinding(ctx context.Context, actor ManagedServiceActor, bindingID string) (BindingRetirementResult, error) {
	if !validControlCorrelation(bindingID) {
		return BindingRetirementResult{}, ErrInvalidRequest
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	result := BindingRetirementResult{Binding: BindingRetirement{BindingID: bindingID, RetirementReason: "remove"}}
	err := r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeCleanupServiceTx(ctx, tx, actor); err != nil {
			return err
		}
		binding, err := loadWorkerBindingTx(ctx, tx, bindingID)
		if errors.Is(err, ErrBindingNotRegistered) {
			var serviceID string
			var retired int64
			err = tx.QueryRowContext(ctx, `SELECT service_id, retired_at_us FROM worker_binding_tombstones WHERE binding_id = ?`, bindingID).Scan(&serviceID, &retired)
			if err == nil {
				if serviceID != actor.ServiceID {
					return ErrForbidden
				}
				result.Replayed = true
			} else if errors.Is(err, sql.ErrNoRows) {
				retired = r.now().UnixMicro()
				_, err = tx.ExecContext(ctx, `INSERT INTO worker_binding_tombstones(binding_id, service_id, retired_at_us, retirement_reason)
VALUES(?, ?, ?, 'remove')`, bindingID, actor.ServiceID, retired)
			}
			result.Binding.RetiredAt = fromUnixMicro(retired)
			return err
		}
		if err != nil {
			return err
		}
		if binding.ServiceID.String != actor.ServiceID {
			return ErrForbidden
		}
		var retired sql.NullInt64
		if err := tx.QueryRowContext(ctx, "SELECT retired_at_us FROM worker_bindings WHERE binding_id = ?", bindingID).Scan(&retired); err != nil {
			return err
		}
		result.Replayed = retired.Valid
		if !retired.Valid {
			retired.Int64 = r.now().UnixMicro()
			if _, err := tx.ExecContext(ctx, `UPDATE worker_bindings SET retired_at_us = ?, retirement_reason = 'remove' WHERE binding_id = ?`, retired.Int64, bindingID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE managed_recovery_authorities SET state='cut_off',epoch=epoch+1 WHERE binding_id=? AND state IN ('active','outcome_unknown')`, bindingID); err != nil {
				return err
			}
		}
		result.Binding.RetiredAt = fromUnixMicro(retired.Int64)
		if binding.MemberID != "" {
			result.Binding.MemberID, result.Binding.MemberEpoch = &binding.MemberID, &binding.MemberEpoch
			result.ControlOwner, err = loadManagedControlTx(ctx, tx, binding.MemberID)
		}
		return err
	})
	return result, err
}

func (r *Repository) authorizeCleanupServiceTx(ctx context.Context, tx *sql.Tx, actor ManagedServiceActor) error {
	if actor.Actor.Role != "" {
		return ErrForbidden
	}
	return r.authorizeManagedServiceTx(ctx, tx, actor)
}
