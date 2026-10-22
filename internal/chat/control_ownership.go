package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/identity"
	"strings"
)

type ManagedControlOwner struct {
	ControlMode        string          `json:"control_mode"`
	ServiceID          string          `json:"service_id"`
	EnablementRevision int64           `json:"enablement_revision"`
	BindingID          string          `json:"binding_id"`
	AcquisitionID      string          `json:"acquisition_id"`
	Revision           int64           `json:"revision"`
	EffectAuthority    EffectAuthority `json:"-"`
}

// ManagedControlResult names the member and, with it, the member's current
// authority epoch. At a successful claim that epoch is the one the binding
// captured, which the manager records for its next exact confirmation.
type ManagedControlResult struct {
	MemberID    string               `json:"member_id"`
	MemberEpoch *int64               `json:"member_epoch"`
	Owner       *ManagedControlOwner `json:"owner"`
}

func (result *ManagedControlResult) setMemberEpochTx(ctx context.Context, tx *sql.Tx) error {
	if result.MemberID == "" {
		result.MemberEpoch = nil
		return nil
	}
	var epoch int64
	if err := tx.QueryRowContext(ctx, "SELECT authority_epoch FROM members WHERE member_id = ?", result.MemberID).Scan(&epoch); err != nil {
		return fmt.Errorf("read member epoch: %w", err)
	}
	result.MemberEpoch = &epoch
	return nil
}

type ManagedControlClaimRequest struct {
	Subject                                            AgentSubject
	DisplayName, Description, BindingID, AcquisitionID string
	ExpectedRevision                                   int64
	EffectAuthority                                    EffectAuthority
}
type ManagedControlReleaseRequest struct {
	MemberID string
	Owner    ManagedControlOwner
}

func validControlCorrelation(value string) bool {
	return value != "" && len(value) <= 256 && strings.TrimSpace(value) == value && !strings.ContainsRune(value, '\x00')
}
func loadManagedControlTx(ctx context.Context, tx *sql.Tx, memberID string) (*ManagedControlOwner, error) {
	var owner ManagedControlOwner
	var command sql.NullString
	var epoch sql.NullInt64
	err := tx.QueryRowContext(ctx, "SELECT control_mode,owner_service_id,owner_enablement_revision,owner_binding_id,owner_acquisition_id,ownership_revision,authority_command_id,authority_epoch FROM agent_control_owners WHERE member_id=?", memberID).Scan(&owner.ControlMode, &owner.ServiceID, &owner.EnablementRevision, &owner.BindingID, &owner.AcquisitionID, &owner.Revision, &command, &epoch)
	owner.EffectAuthority = EffectAuthority{CommandID: command.String, Epoch: epoch.Int64}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &owner, err
}
func (r *Repository) InspectManagedControl(ctx context.Context, actor ManagedServiceActor, subject AgentSubject) (ManagedControlResult, error) {
	if validateAgentInput(subject, "Worker") != nil {
		return ManagedControlResult{}, ErrInvalidRequest
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var result ManagedControlResult
	err := r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		if actor.Actor.Role != "" {
			return ErrForbidden
		}
		if err := r.authorizeManagedServiceTx(ctx, tx, actor); err != nil {
			return err
		}
		// Only the subject's live row: retired rows are history.
		err := tx.QueryRowContext(ctx, "SELECT member_id FROM agent_members WHERE connector_namespace=? AND connector_subject_value=? AND retired_at_us IS NULL", subject.Namespace, subject.Value).Scan(&result.MemberID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if result.Owner, err = loadManagedControlTx(ctx, tx, result.MemberID); err != nil {
			return err
		}
		return result.setMemberEpochTx(ctx, tx)
	})
	return result, err
}

// ClaimManagedControl reserves an exact native identity without an online
// attachment. A replay cannot revive a released physical acquisition.
func (r *Repository) ClaimManagedControl(ctx context.Context, actor ManagedServiceActor, request ManagedControlClaimRequest) (ManagedControlResult, error) {
	if validateAgentInput(request.Subject, request.DisplayName) != nil || !validControlCorrelation(request.BindingID) || !validControlCorrelation(request.AcquisitionID) || request.ExpectedRevision < 0 {
		return ManagedControlResult{}, ErrInvalidRequest
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var result ManagedControlResult
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if actor.Actor.Role != "" {
			return ErrForbidden
		}
		if err := r.authorizeManagedServiceTx(ctx, tx, actor); err != nil {
			return err
		}
		// The binding must be registered by this service before any claim. A
		// linked binding claims exactly its member; it never looks the subject
		// up again, and the supplied conversation must be that member's.
		if err := requireUnretiredBindingTx(ctx, tx, actor.ServiceID, request.BindingID); err != nil {
			return err
		}
		binding, err := loadWorkerBindingTx(ctx, tx, request.BindingID)
		if err != nil {
			return err
		}
		if binding.ServiceID.String != actor.ServiceID {
			return ErrBindingConflict
		}
		kind := ""
		legacy := !validEffectAuthority(request.EffectAuthority) && !validEffectAuthority(binding.Authority)
		if !legacy {
			kind, err = r.authorizeEffectTx(ctx, tx, actor, request.EffectAuthority, "worker.spawn", "worker.enroll", "controller.acquire", "worker.clear")
			if err != nil {
				return err
			}
		}
		rotate := false
		var member Member
		if binding.MemberID != "" {
			member, err = getMemberTx(ctx, tx, binding.MemberID, "")
			if err != nil {
				return err
			}
			if member.ConnectorNamespace != request.Subject.Namespace || member.ConnectorSubjectValue != request.Subject.Value {
				rotate, err = r.mayReplaceWorkerConversationTx(ctx, tx, actor, request, binding)
				if err != nil {
					return err
				}
				if !rotate {
					return ErrBindingConflict
				}
			}
			if err := requireCurrentIncarnationTx(ctx, tx, binding.MemberID, binding.MemberEpoch); err != nil {
				return err
			}
		} else {
			if binding.Subject != nil && *binding.Subject != request.Subject {
				return ErrBindingConflict
			}
			member, err = findLiveAgentBySubjectTx(ctx, tx, request.Subject)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
		}
		result.MemberID = member.ID
		current, err := loadManagedControlTx(ctx, tx, member.ID)
		if err != nil {
			return err
		}
		if kind == "manager_recovery" {
			var source ManagedControlOwner
			err := tx.QueryRowContext(ctx, `SELECT 'byoc',source_service_id,source_enablement_revision,source_binding_id,source_acquisition_id,source_revision FROM managed_recovery_authorities WHERE service_id=? AND command_id=? AND binding_id=? AND member_id=?`, actor.ServiceID, request.EffectAuthority.CommandID, request.BindingID, member.ID).Scan(&source.ControlMode, &source.ServiceID, &source.EnablementRevision, &source.BindingID, &source.AcquisitionID, &source.Revision)
			if err != nil || current == nil || current.ControlMode != "byoc" || !sameManagedOwner(*current, source) {
				return ErrConflict
			}
		}
		var revision int64
		if current != nil {
			revision = current.Revision
			if current.ServiceID == actor.ServiceID && current.EnablementRevision == actor.EnablementRevision && current.BindingID == request.BindingID && current.AcquisitionID == request.AcquisitionID {
				if current.ControlMode == "managed" && request.ExpectedRevision == revision-1 {
					if current.EffectAuthority != request.EffectAuthority {
						return ErrIdempotencyConflict
					}
					if member.Membership == MemberDismissed {
						return ErrMemberDismissed
					}
					result.Owner = current
					return result.setMemberEpochTx(ctx, tx)
				}
				return ErrStaleRevision
			}
			if current.ControlMode == "managed" {
				return ErrConflict
			}
		}
		if request.ExpectedRevision != revision {
			return ErrStaleRevision
		}
		if member.CurrentSessionID != "" {
			return ErrMemberAlreadyOnline
		}
		if rotate {
			if _, err := tx.ExecContext(ctx, `UPDATE agent_members SET connector_namespace=?,connector_subject_value=? WHERE member_id=? AND retired_at_us IS NULL`, request.Subject.Namespace, request.Subject.Value, member.ID); err != nil {
				return err
			}
			if binding.Subject != nil {
				if _, err := tx.ExecContext(ctx, `UPDATE worker_bindings SET subject_namespace=?,subject_value=? WHERE binding_id=?`, request.Subject.Namespace, request.Subject.Value, request.BindingID); err != nil {
					return err
				}
			}
		}
		if binding.MemberID == "" {
			member, _, err = r.findOrCreateAgentTx(ctx, tx, request.Subject, request.DisplayName, request.Description, false)
			if err != nil {
				return err
			}
			linked, err := tx.ExecContext(ctx, `UPDATE worker_bindings SET member_id = ?, member_epoch = ?, linked_at_us = ?
WHERE binding_id = ? AND member_id IS NULL`, member.ID, member.AuthorityEpoch, r.now().UnixMicro(), request.BindingID)
			if err != nil {
				return fmt.Errorf("link worker binding: %w", err)
			}
			if count, err := linked.RowsAffected(); err != nil {
				return err
			} else if count != 1 {
				return ErrBindingConflict
			}
		}
		result.MemberID = member.ID
		owner := ManagedControlOwner{ControlMode: "managed", ServiceID: actor.ServiceID, EnablementRevision: actor.EnablementRevision, BindingID: request.BindingID, AcquisitionID: request.AcquisitionID, Revision: revision + 1, EffectAuthority: request.EffectAuthority}
		var ak, ac, ae any
		if !legacy {
			ak, ac, ae = kind, request.EffectAuthority.CommandID, request.EffectAuthority.Epoch
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_control_owners(member_id,control_mode,owner_service_id,owner_enablement_revision,owner_binding_id,owner_acquisition_id,ownership_revision,authority_kind,authority_command_id,authority_epoch) VALUES(?,'managed',?,?,?,?,?,?,?,?) ON CONFLICT(member_id) DO UPDATE SET control_mode='managed',owner_service_id=excluded.owner_service_id,owner_enablement_revision=excluded.owner_enablement_revision,owner_binding_id=excluded.owner_binding_id,owner_acquisition_id=excluded.owner_acquisition_id,ownership_revision=excluded.ownership_revision,authority_kind=excluded.authority_kind,authority_command_id=excluded.authority_command_id,authority_epoch=excluded.authority_epoch`, member.ID, owner.ServiceID, owner.EnablementRevision, owner.BindingID, owner.AcquisitionID, owner.Revision, ak, ac, ae)
		result.Owner = &owner
		if err != nil {
			return err
		}
		return result.setMemberEpochTx(ctx, tx)
	})
	if err == nil {
		r.syncLiveMemberAfterCommitLocked(ctx, result.MemberID, true)
	}
	return result, err
}

// ReleaseManagedControl compares the captured owner, never whichever
// acquisition happens to be current when a delayed cleanup arrives.
func (r *Repository) ReleaseManagedControl(ctx context.Context, actor ManagedServiceActor, request ManagedControlReleaseRequest) (ManagedControlResult, error) {
	if identity.Validate(request.MemberID, "mem") != nil || !validControlCorrelation(request.Owner.BindingID) || !validControlCorrelation(request.Owner.AcquisitionID) || request.Owner.Revision < 1 {
		return ManagedControlResult{}, ErrInvalidRequest
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	result := ManagedControlResult{MemberID: request.MemberID}
	err := r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		if actor.Actor.Role != "" {
			return ErrForbidden
		}
		if err := r.authorizeManagedServiceTx(ctx, tx, actor); err != nil {
			return err
		}
		current, err := loadManagedControlTx(ctx, tx, request.MemberID)
		if err != nil {
			return err
		}
		if current == nil {
			return ErrNotFound
		}
		wanted := request.Owner
		if actor.ServiceID != wanted.ServiceID || wanted.EnablementRevision > actor.EnablementRevision || current.ServiceID != wanted.ServiceID || current.EnablementRevision != wanted.EnablementRevision || current.BindingID != wanted.BindingID || current.AcquisitionID != wanted.AcquisitionID || current.Revision != wanted.Revision {
			return ErrStaleRevision
		}
		if current.ControlMode == "managed" {
			if _, err := tx.ExecContext(ctx, "UPDATE agent_control_owners SET control_mode='byoc' WHERE member_id=?", request.MemberID); err != nil {
				return err
			}
		}
		current.ControlMode = "byoc"
		result.Owner = current
		return result.setMemberEpochTx(ctx, tx)
	})
	if err == nil {
		r.syncLiveMemberAfterCommitLocked(ctx, result.MemberID, true)
	}
	return result, err
}
func (r *Repository) authorizeControlAttachmentTx(ctx context.Context, tx *sql.Tx, memberID string, owner *ManagedServiceActor) error {
	current, err := loadManagedControlTx(ctx, tx, memberID)
	if err != nil {
		return err
	}
	if owner == nil {
		if current != nil && current.ControlMode == "managed" {
			return ErrMemberAlreadyOnline
		}
		return nil
	}
	if owner.Actor.Role != "" {
		return ErrForbidden
	}
	if err := r.authorizeManagedServiceTx(ctx, tx, *owner); err != nil {
		return err
	}
	if err := requireUnretiredBindingTx(ctx, tx, owner.ServiceID, owner.BindingID); err != nil {
		return err
	}
	if current == nil || current.ControlMode != "managed" || current.ServiceID != owner.ServiceID || current.EnablementRevision != owner.EnablementRevision || current.BindingID != owner.BindingID || current.AcquisitionID != owner.AcquisitionID || current.Revision != owner.OwnershipRevision {
		return ErrSessionFence
	}
	if current.EffectAuthority != owner.EffectAuthority {
		return ErrSessionFence
	}
	if strings.HasPrefix(current.EffectAuthority.CommandID, "cmd_manager_recovery_") {
		var valid bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM managed_recovery_authorities WHERE service_id=? AND command_id=? AND binding_id=? AND member_id=?)`, owner.ServiceID, current.EffectAuthority.CommandID, owner.BindingID, memberID).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return ErrSessionFence
		}
	}
	// Migration compatibility is deliberately narrow: only an exact owner
	// persisted before 0026 has no authority tuple. Such an owner may continue
	// attaching without fabricating one; claims and new registrations cannot
	// enter this branch.
	if !validEffectAuthority(current.EffectAuthority) {
		binding, err := loadWorkerBindingTx(ctx, tx, owner.BindingID)
		if err != nil {
			return err
		}
		if binding.MemberID != memberID {
			return ErrBindingConflict
		}
		return requireCurrentIncarnationTx(ctx, tx, memberID, binding.MemberEpoch)
	}
	// Continuation is tied to the exact persisted authority. A dispatched
	// command or active recovery may attach; a proved successful command may
	// continue only this already-owned acquisition.
	if _, err := r.authorizeEffectTx(ctx, tx, *owner, current.EffectAuthority, "worker.spawn", "worker.enroll", "controller.acquire", "worker.clear"); err != nil {
		if strings.HasPrefix(current.EffectAuthority.CommandID, "cmd_manager_recovery_") {
			var valid bool
			qerr := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM managed_recovery_authorities WHERE service_id=? AND command_id=? AND binding_id=? AND member_id=? AND epoch=? AND state='succeeded')`, owner.ServiceID, current.EffectAuthority.CommandID, owner.BindingID, memberID, current.EffectAuthority.Epoch).Scan(&valid)
			if qerr != nil {
				return qerr
			}
			if !valid {
				return ErrSessionFence
			}
			goto authorityAccepted
		}
		var service, operation, state string
		var epoch int64
		var cutoff sql.NullString
		qerr := tx.QueryRowContext(ctx, `SELECT service_id,operation_id,state,effect_epoch,effect_cutoff_reason FROM plugin_service_commands WHERE command_id=?`, current.EffectAuthority.CommandID).Scan(&service, &operation, &state, &epoch, &cutoff)
		if qerr != nil || service != owner.ServiceID || state != "succeeded" || cutoff.Valid || epoch != current.EffectAuthority.Epoch || (operation != "worker.spawn" && operation != "worker.enroll" && operation != "controller.acquire" && operation != "worker.clear") {
			return ErrSessionFence
		}
	}
authorityAccepted:
	// The owning binding's captured incarnation must still be current.
	binding, err := loadWorkerBindingTx(ctx, tx, owner.BindingID)
	if err != nil {
		return err
	}
	if binding.MemberID != memberID {
		return ErrBindingConflict
	}
	return requireCurrentIncarnationTx(ctx, tx, memberID, binding.MemberEpoch)
}
