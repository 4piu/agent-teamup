package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
)

const managedServicePluginID = "teamup.session-manager"

var managedFenceTokenPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,128}$`)

// ManagedServiceActor is a service-session projection, not a user-controlled
// permission grant. Every mutation rechecks its current enabled generation in
// the same core write transaction as the fence and delivery changes.
type ManagedServiceActor struct {
	Actor              Actor
	SessionID          string
	ServerInstanceID   string
	ServiceID          string
	PluginID           string
	EnablementRevision int64
	BindingID          string
	AcquisitionID      string
	OwnershipRevision  int64
}

type ManagedDeliveryFence struct {
	MemberID       string     `json:"member_id"`
	State          string     `json:"state"`
	Revision       int64      `json:"revision"`
	OperationToken string     `json:"operation_token,omitempty"`
	UpdatedAt      *time.Time `json:"updated_at,omitempty"`
}

type ManagedFenceRequest struct {
	ExpectedRevision int64  `json:"expected_revision"`
	OperationToken   string `json:"operation_token"`
}

// ManagedFenceRecoveryRequest atomically retires an uncertain release token.
// ExpectedRevision is the revision of the original fenced state, not a
// recently observed revision: an accepted release may still be in flight.
type ManagedFenceRecoveryRequest struct {
	ExpectedRevision int64  `json:"expected_revision"`
	OperationToken   string `json:"operation_token"`
	RecoveryToken    string `json:"recovery_token"`
}

type ManagedFenceResult struct {
	Fence               ManagedDeliveryFence `json:"fence"`
	CancelledDeliveries int                  `json:"cancelled_deliveries"`
	Replayed            bool                 `json:"replayed"`
}

func managedFenceEventActor(actor ManagedServiceActor) Actor {
	if actor.Actor.Role == session.RoleOperator {
		return actor.Actor
	}
	return Actor{Role: session.RoleService, ServiceID: actor.ServiceID}
}

func validateManagedFenceRequest(memberID string, request ManagedFenceRequest) error {
	if identity.Validate(memberID, "mem") != nil || request.ExpectedRevision < 0 ||
		!managedFenceTokenPattern.MatchString(request.OperationToken) {
		return fmt.Errorf("%w: invalid managed fence request", ErrInvalidRequest)
	}
	return nil
}

func validateManagedFenceRecoveryRequest(memberID string, request ManagedFenceRecoveryRequest) error {
	if identity.Validate(memberID, "mem") != nil || request.ExpectedRevision < 1 ||
		!managedFenceTokenPattern.MatchString(request.OperationToken) ||
		!managedFenceTokenPattern.MatchString(request.RecoveryToken) ||
		request.OperationToken == request.RecoveryToken {
		return fmt.Errorf("%w: invalid managed fence recovery request", ErrInvalidRequest)
	}
	return nil
}

func (r *Repository) authorizeManagedServiceTx(ctx context.Context, tx *sql.Tx, actor ManagedServiceActor) error {
	if actor.Actor.Role == session.RoleOperator {
		return r.authorizeRoomAdmin(ctx, tx, actor.Actor, true)
	}
	if actor.PluginID != managedServicePluginID || identity.Validate(actor.SessionID, "ses") != nil ||
		identity.Validate(actor.ServiceID, "svc") != nil ||
		actor.ServerInstanceID != r.sessions.ServerInstanceID() || actor.EnablementRevision < 1 {
		return ErrForbidden
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
SELECT 1 FROM plugin_service_sessions s
JOIN plugin_service_current_sessions c ON c.service_id = s.service_id AND c.session_id = s.session_id
JOIN plugin_enablements e ON e.service_id = s.service_id
WHERE s.session_id = ? AND s.service_id = ? AND s.server_instance_id = ?
  AND s.enablement_revision = ? AND s.status = 'active' AND s.expires_at_us > ?
  AND e.plugin_id = ? AND e.enabled = 1 AND e.revision = s.enablement_revision)`,
		actor.SessionID, actor.ServiceID, actor.ServerInstanceID, actor.EnablementRevision,
		r.now().UnixMicro(), managedServicePluginID).Scan(&allowed)
	if err != nil {
		return fmt.Errorf("authorize managed service: %w", err)
	}
	if !allowed {
		return ErrBridgeServiceFence
	}
	return nil
}

func loadManagedFenceTx(ctx context.Context, tx *sql.Tx, memberID string) (ManagedDeliveryFence, error) {
	fence := ManagedDeliveryFence{MemberID: memberID, State: "released"}
	var updated int64
	err := tx.QueryRowContext(ctx, `SELECT state, revision, operation_token, updated_at_us
FROM managed_delivery_fences WHERE member_id = ?`, memberID).Scan(
		&fence.State, &fence.Revision, &fence.OperationToken, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return fence, nil
	}
	if err != nil {
		return ManagedDeliveryFence{}, fmt.Errorf("load managed delivery fence: %w", err)
	}
	value := time.UnixMicro(updated).UTC()
	fence.UpdatedAt = &value
	return fence, nil
}

func rejectManagedFenceTx(ctx context.Context, tx *sql.Tx, memberID string) error {
	var fenced bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
SELECT 1 FROM managed_delivery_fences WHERE member_id = ? AND state = 'fenced')`, memberID).Scan(&fenced); err != nil {
		return fmt.Errorf("check managed delivery fence: %w", err)
	}
	if fenced {
		return fmt.Errorf("%w: %s", ErrManagedDeliveryFenced, memberID)
	}
	return nil
}

// ManagedFence blocks new native effects and cancels only work that has not
// started. The writer lock serializes this transaction with send, redelivery,
// and input start; already-executing work remains untouched.
func (r *Repository) ManagedFence(ctx context.Context, actor ManagedServiceActor, memberID string, request ManagedFenceRequest) (ManagedFenceResult, error) {
	if err := validateManagedFenceRequest(memberID, request); err != nil {
		return ManagedFenceResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var result ManagedFenceResult
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeManagedServiceTx(ctx, tx, actor); err != nil {
			return err
		}
		if err := requireActiveAgentMemberTx(ctx, tx, memberID); err != nil {
			return err
		}
		current, err := loadManagedFenceTx(ctx, tx, memberID)
		if err != nil {
			return err
		}
		if current.OperationToken == request.OperationToken && current.Revision > 0 {
			if current.State != "fenced" || request.ExpectedRevision != current.Revision-1 {
				return ErrStaleRevision
			}
			result.Fence, result.Replayed = current, true
			return nil
		}
		if current.Revision != request.ExpectedRevision {
			return ErrStaleRevision
		}
		if current.State == "fenced" {
			return ErrConflict
		}
		now := r.now().UnixMicro()
		if current.Revision == 0 {
			_, err = tx.ExecContext(ctx, `INSERT INTO managed_delivery_fences(
member_id, state, revision, pause_generation, operation_token, updated_at_us) VALUES(?, 'fenced', 1, 1, ?, ?)`,
				memberID, request.OperationToken, now)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE managed_delivery_fences SET
state = 'fenced', revision = revision + 1, pause_generation = pause_generation + 1, operation_token = ?, updated_at_us = max(?, updated_at_us)
WHERE member_id = ? AND state = 'released' AND revision = ?`, request.OperationToken, now, memberID, current.Revision)
		}
		if err != nil {
			return fmt.Errorf("set managed delivery fence: %w", err)
		}
		result.CancelledDeliveries, err = r.cancelPendingManagedDeliveriesTx(ctx, tx, actor, memberID, now)
		if err != nil {
			return err
		}
		result.Fence, err = loadManagedFenceTx(ctx, tx, memberID)
		if err != nil {
			return err
		}
		return r.appendEvent(ctx, tx, managedFenceEventActor(actor), "member.delivery_fence.updated", "member", memberID,
			&result.Fence.Revision, map[string]any{"state": result.Fence.State})
	})
	if err == nil {
		r.syncLiveMemberAfterCommitLocked(ctx, memberID, true)
	}
	return result, err
}

func (r *Repository) cancelPendingManagedDeliveriesTx(ctx context.Context, tx *sql.Tx, actor ManagedServiceActor, memberID string, now int64) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT delivery_id, revision FROM deliveries
WHERE recipient_member_id = ? AND state = 'pending' ORDER BY created_at_us, delivery_id`, memberID)
	if err != nil {
		return 0, fmt.Errorf("list managed pending deliveries: %w", err)
	}
	type pending struct {
		id       string
		revision int64
	}
	var pendingRows []pending
	for rows.Next() {
		var item pending
		if err := rows.Scan(&item.id, &item.revision); err != nil {
			rows.Close()
			return 0, err
		}
		pendingRows = append(pendingRows, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	for _, item := range pendingRows {
		updated, err := tx.ExecContext(ctx, `UPDATE deliveries SET
state = 'cancelled', revision = revision + 1,
updated_at_us = max(?, updated_at_us, created_at_us),
terminal_at_us = max(?, created_at_us),
terminal_code = 'worker_paused', terminal_summary = 'delivery cancelled before execution because worker was paused'
WHERE delivery_id = ? AND state = 'pending' AND revision = ?`, now, now, item.id, item.revision)
		if err != nil {
			return 0, fmt.Errorf("cancel paused delivery: %w", err)
		}
		if err := requireOneRow(updated); err != nil {
			return 0, err
		}
		revision := item.revision + 1
		if err := r.appendEvent(ctx, tx, managedFenceEventActor(actor), "delivery.cancelled", "delivery", item.id, &revision, nil); err != nil {
			return 0, err
		}
	}
	return len(pendingRows), nil
}

// ManagedRelease requires the exact fence token and revision. Manager calls it
// only after the previous controller is gone and exact attachment is ready.
func (r *Repository) ManagedRelease(ctx context.Context, actor ManagedServiceActor, memberID string, request ManagedFenceRequest) (ManagedFenceResult, error) {
	if err := validateManagedFenceRequest(memberID, request); err != nil {
		return ManagedFenceResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var result ManagedFenceResult
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeManagedServiceTx(ctx, tx, actor); err != nil {
			return err
		}
		if err := requireActiveAgentMemberTx(ctx, tx, memberID); err != nil {
			return err
		}
		current, err := loadManagedFenceTx(ctx, tx, memberID)
		if err != nil {
			return err
		}
		if current.OperationToken != request.OperationToken || current.Revision == 0 {
			return ErrStaleRevision
		}
		if current.State == "released" {
			if current.Revision == request.ExpectedRevision+1 {
				result.Fence, result.Replayed = current, true
				return nil
			}
			return ErrStaleRevision
		}
		if current.Revision != request.ExpectedRevision {
			return ErrStaleRevision
		}
		now := r.now().UnixMicro()
		updated, err := tx.ExecContext(ctx, `UPDATE managed_delivery_fences SET
state = 'released', revision = revision + 1, updated_at_us = max(?, updated_at_us)
WHERE member_id = ? AND state = 'fenced' AND revision = ? AND operation_token = ?`,
			now, memberID, current.Revision, request.OperationToken)
		if err != nil {
			return fmt.Errorf("release managed delivery fence: %w", err)
		}
		if err := requireOneRow(updated); err != nil {
			return err
		}
		result.Fence, err = loadManagedFenceTx(ctx, tx, memberID)
		if err != nil {
			return err
		}
		return r.appendEvent(ctx, tx, managedFenceEventActor(actor), "member.delivery_fence.updated", "member", memberID,
			&result.Fence.Revision, map[string]any{"state": result.Fence.State})
	})
	if err == nil {
		r.syncLiveMemberAfterCommitLocked(ctx, memberID, true)
	}
	return result, err
}

// ManagedRecoverFence retires an uncertain release request under the same
// writer lock as release and delivery admission. If release committed first,
// pending work is cancelled while the fence is restored. If recovery commits
// first, rotating the token makes a delayed release stale.
func (r *Repository) ManagedRecoverFence(ctx context.Context, actor ManagedServiceActor, memberID string, request ManagedFenceRecoveryRequest) (ManagedFenceResult, error) {
	if err := validateManagedFenceRecoveryRequest(memberID, request); err != nil {
		return ManagedFenceResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var result ManagedFenceResult
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeManagedServiceTx(ctx, tx, actor); err != nil {
			return err
		}
		if err := requireActiveAgentMemberTx(ctx, tx, memberID); err != nil {
			return err
		}
		current, err := loadManagedFenceTx(ctx, tx, memberID)
		if err != nil {
			return err
		}
		if current.State == "fenced" && current.OperationToken == request.RecoveryToken &&
			(current.Revision == request.ExpectedRevision+1 || current.Revision == request.ExpectedRevision+2) {
			result.Fence, result.Replayed = current, true
			return nil
		}
		if current.OperationToken != request.OperationToken ||
			!(current.State == "fenced" && current.Revision == request.ExpectedRevision ||
				current.State == "released" && current.Revision == request.ExpectedRevision+1) {
			return ErrStaleRevision
		}
		now := r.now().UnixMicro()
		updated, err := tx.ExecContext(ctx, `UPDATE managed_delivery_fences SET
state = 'fenced', revision = revision + 1, operation_token = ?, updated_at_us = max(?, updated_at_us)
WHERE member_id = ? AND state = ? AND revision = ? AND operation_token = ?`,
			request.RecoveryToken, now, memberID, current.State, current.Revision, request.OperationToken)
		if err != nil {
			return fmt.Errorf("recover managed delivery fence: %w", err)
		}
		if err := requireOneRow(updated); err != nil {
			return err
		}
		result.Fence, err = loadManagedFenceTx(ctx, tx, memberID)
		if err != nil {
			return err
		}
		return r.appendEvent(ctx, tx, managedFenceEventActor(actor), "member.delivery_fence.updated", "member", memberID,
			&result.Fence.Revision, map[string]any{"state": result.Fence.State})
	})
	if err == nil {
		r.syncLiveMemberAfterCommitLocked(ctx, memberID, true)
	}
	return result, err
}

func (r *Repository) ManagedFenceStatus(ctx context.Context, actor ManagedServiceActor, memberID string) (ManagedDeliveryFence, error) {
	if identity.Validate(memberID, "mem") != nil {
		return ManagedDeliveryFence{}, fmt.Errorf("%w: invalid member ID", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var fence ManagedDeliveryFence
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeManagedServiceTx(ctx, tx, actor); err != nil {
			return err
		}
		if err := requireActiveAgentMemberTx(ctx, tx, memberID); err != nil {
			return err
		}
		var err error
		fence, err = loadManagedFenceTx(ctx, tx, memberID)
		return err
	})
	return fence, err
}

func requireActiveAgentMemberTx(ctx context.Context, tx *sql.Tx, memberID string) error {
	var status string
	err := tx.QueryRowContext(ctx, `SELECT m.status FROM members m
JOIN agent_members a ON a.member_id = m.member_id WHERE m.member_id = ?`, memberID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("load managed member: %w", err)
	}
	if status != string(MemberActive) {
		return ErrMemberDismissed
	}
	return nil
}
