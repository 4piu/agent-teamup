package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrBindingConflict reports a well-formed request that conflicts with a
	// registered binding: another service, another member or conversation.
	ErrBindingConflict = errors.New("binding conflicts with its registration")
	// ErrBindingNotRegistered reports a binding the core has no record of.
	ErrBindingNotRegistered = errors.New("binding is not registered")
)

// Worker binding registration modes.
const (
	BindingRegisterNew     = "new"
	BindingRegisterConfirm = "confirm"
)

// BindingRegistrationRequest registers a manager binding before any
// worker-effect launch (new), or confirms an existing registration before a
// launch on an existing binding (confirm).
type BindingRegistrationRequest struct {
	Mode      string
	BindingID string
	// Origin and CommandID are set for new: spawn or enroll.
	Origin    string
	CommandID string
	// Subject is required for an enroll and forbidden for a spawn.
	Subject *AgentSubject
	// MemberID is the recorded member for confirm; empty means unlinked.
	MemberID        string
	EffectAuthority EffectAuthority
}

// BindingRegistrationResult is the registration's link snapshot. A replayed
// snapshot is not effect authority: confirm revalidates before a launch.
type BindingRegistrationResult struct {
	BindingID   string
	Origin      string
	Linked      bool
	MemberID    string
	MemberEpoch int64
	Replayed    bool
}

type workerBinding struct {
	ServiceID            sql.NullString
	Origin               string
	CommandID            sql.NullString
	Subject              *AgentSubject
	MemberID             string
	MemberEpoch          int64
	LinkedAtRegistration bool
	AuthorityKind        string
	Authority            EffectAuthority
}

// registrationSnapshot is the original new-mode response: the link as it was
// at registration, never the link a later claim added.
func (binding workerBinding) registrationSnapshot(bindingID string) BindingRegistrationResult {
	if !binding.LinkedAtRegistration {
		return BindingRegistrationResult{BindingID: bindingID, Origin: binding.Origin, Replayed: true}
	}
	return binding.result(bindingID, true)
}

func (binding workerBinding) result(bindingID string, replayed bool) BindingRegistrationResult {
	return BindingRegistrationResult{
		BindingID: bindingID, Origin: binding.Origin, Linked: binding.MemberID != "",
		MemberID: binding.MemberID, MemberEpoch: binding.MemberEpoch, Replayed: replayed,
	}
}

func loadWorkerBindingTx(ctx context.Context, tx *sql.Tx, bindingID string) (workerBinding, error) {
	var binding workerBinding
	var namespace, value, memberID sql.NullString
	var epoch sql.NullInt64
	var authorityKind, authorityCommand sql.NullString
	var authorityEpoch sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT service_id, origin, command_id, subject_namespace, subject_value, member_id, member_epoch,
linked_at_registration, authority_kind, authority_command_id, authority_epoch FROM worker_bindings WHERE binding_id = ?`, bindingID).Scan(
		&binding.ServiceID, &binding.Origin, &binding.CommandID, &namespace, &value, &memberID, &epoch, &binding.LinkedAtRegistration, &authorityKind, &authorityCommand, &authorityEpoch)
	if errors.Is(err, sql.ErrNoRows) {
		return workerBinding{}, ErrBindingNotRegistered
	}
	if err != nil {
		return workerBinding{}, fmt.Errorf("read worker binding: %w", err)
	}
	if namespace.Valid {
		binding.Subject = &AgentSubject{Namespace: namespace.String, Value: value.String}
	}
	binding.MemberID, binding.MemberEpoch = memberID.String, epoch.Int64
	binding.AuthorityKind, binding.Authority = authorityKind.String, EffectAuthority{CommandID: authorityCommand.String, Epoch: authorityEpoch.Int64}
	return binding, nil
}

// RegisterWorkerBinding records or confirms a managed binding. Every path
// compares the registration's service with the authenticated service.
func (r *Repository) RegisterWorkerBinding(ctx context.Context, actor ManagedServiceActor, request BindingRegistrationRequest) (BindingRegistrationResult, error) {
	if !validControlCorrelation(request.BindingID) {
		return BindingRegistrationResult{}, fmt.Errorf("%w: invalid binding_id", ErrInvalidRequest)
	}
	switch request.Mode {
	case BindingRegisterNew:
		if request.Origin != "spawn" && request.Origin != "enroll" || !validControlCorrelation(request.CommandID) || request.MemberID != "" {
			return BindingRegistrationResult{}, fmt.Errorf("%w: invalid new registration", ErrInvalidRequest)
		}
		if (request.Origin == "enroll") != (request.Subject != nil) {
			return BindingRegistrationResult{}, fmt.Errorf("%w: an enroll needs a subject and a spawn must not have one", ErrInvalidRequest)
		}
		if request.Subject != nil && validateAgentInput(*request.Subject, "Worker") != nil {
			return BindingRegistrationResult{}, fmt.Errorf("%w: invalid subject", ErrInvalidRequest)
		}
	case BindingRegisterConfirm:
		if request.Origin != "" || request.CommandID != "" || request.Subject != nil {
			return BindingRegistrationResult{}, fmt.Errorf("%w: invalid confirm", ErrInvalidRequest)
		}
	default:
		return BindingRegistrationResult{}, fmt.Errorf("%w: unknown registration mode", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var result BindingRegistrationResult
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if actor.Actor.Role != "" {
			return ErrForbidden
		}
		if err := r.authorizeManagedServiceTx(ctx, tx, actor); err != nil {
			return err
		}
		if err := requireUnretiredBindingTx(ctx, tx, actor.ServiceID, request.BindingID); err != nil {
			return err
		}
		existing, err := loadWorkerBindingTx(ctx, tx, request.BindingID)
		if err != nil && !errors.Is(err, ErrBindingNotRegistered) {
			return err
		}
		registered := err == nil
		kind := ""
		legacy := !validEffectAuthority(request.EffectAuthority) && registered && !validEffectAuthority(existing.Authority)
		if !legacy {
			operations := []string{"worker.spawn", "worker.enroll", "controller.acquire", "worker.clear"}
			if request.Mode == BindingRegisterNew {
				operations = []string{"worker." + request.Origin}
			}
			kind, err = r.authorizeEffectTx(ctx, tx, actor, request.EffectAuthority, operations...)
			if err != nil {
				return err
			}
			if request.Mode == BindingRegisterNew && request.CommandID != request.EffectAuthority.CommandID {
				return ErrIdempotencyConflict
			}
			if kind == "manager_recovery" && request.Mode == BindingRegisterNew {
				return ErrConflict
			}
		}
		if registered && existing.ServiceID.String != actor.ServiceID {
			// A legacy row without a recorded service cannot prove ownership.
			return ErrBindingConflict
		}
		if kind == "manager_recovery" {
			var recoveryMember string
			err := tx.QueryRowContext(ctx, `SELECT member_id FROM managed_recovery_authorities WHERE service_id=? AND command_id=? AND binding_id=?`, actor.ServiceID, request.EffectAuthority.CommandID, request.BindingID).Scan(&recoveryMember)
			if err != nil || recoveryMember != existing.MemberID || recoveryMember != request.MemberID {
				return ErrConflict
			}
		}
		if request.Mode == BindingRegisterNew {
			if registered {
				if existing.Origin != request.Origin || existing.CommandID.String != request.CommandID || !sameSubject(existing.Subject, request.Subject) || (!legacy && (existing.Authority != request.EffectAuthority || existing.AuthorityKind != kind)) {
					return ErrIdempotencyConflict
				}
				result = existing.registrationSnapshot(request.BindingID)
				return nil
			}
			result, err = r.insertNewWorkerBindingTx(ctx, tx, actor, request)
			return err
		}
		if !registered {
			if request.MemberID != "" {
				return ErrBindingNotRegistered
			}
			// A pre-P1 manager binding that never claimed: adopted unlinked.
			if _, err := tx.ExecContext(ctx, `INSERT INTO worker_bindings(binding_id, service_id, origin, registered_at_us)
VALUES(?, ?, 'legacy', ?)`, request.BindingID, actor.ServiceID, r.now().UnixMicro()); err != nil {
				return fmt.Errorf("adopt legacy binding: %w", err)
			}
			result = BindingRegistrationResult{BindingID: request.BindingID, Origin: "legacy"}
			return nil
		}
		if existing.MemberID != request.MemberID {
			return ErrBindingConflict
		}
		if existing.MemberID != "" {
			if err := requireCurrentIncarnationTx(ctx, tx, existing.MemberID, existing.MemberEpoch); err != nil {
				return err
			}
		}
		result = existing.result(request.BindingID, false)
		return nil
	})
	return result, err
}

// insertNewWorkerBindingTx links an enroll to the subject's live member at
// registration, before any effect. A spawn, or an enroll of a conversation
// with no member yet, registers unlinked and links at its first claim.
func (r *Repository) insertNewWorkerBindingTx(ctx context.Context, tx *sql.Tx, actor ManagedServiceActor, request BindingRegistrationRequest) (BindingRegistrationResult, error) {
	now := r.now().UnixMicro()
	result := BindingRegistrationResult{BindingID: request.BindingID, Origin: request.Origin}
	var namespace, value, memberID any
	var epoch, linkedAt any
	linkedAtRegistration := false
	if request.Subject != nil {
		namespace, value = request.Subject.Namespace, request.Subject.Value
		member, err := findLiveAgentBySubjectTx(ctx, tx, *request.Subject)
		switch {
		case err == nil:
			result.Linked, result.MemberID, result.MemberEpoch = true, member.ID, member.AuthorityEpoch
			memberID, epoch, linkedAt = member.ID, member.AuthorityEpoch, now
			linkedAtRegistration = true
		case !errors.Is(err, ErrNotFound):
			return BindingRegistrationResult{}, err
		default:
			if retired, err := subjectHasRetiredRowsTx(ctx, tx, *request.Subject); err != nil {
				return BindingRegistrationResult{}, err
			} else if retired {
				return BindingRegistrationResult{}, ErrMemberDismissed
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO worker_bindings(
binding_id, service_id, plugin_id, enablement_revision_registered, origin, command_id,
subject_namespace, subject_value, registered_at_us, member_id, member_epoch, linked_at_us, linked_at_registration
) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		request.BindingID, actor.ServiceID, actor.PluginID, actor.EnablementRevision, request.Origin, request.CommandID,
		namespace, value, now, memberID, epoch, linkedAt, linkedAtRegistration); err != nil {
		return BindingRegistrationResult{}, fmt.Errorf("register worker binding: %w", err)
	}
	if !validEffectAuthority(request.EffectAuthority) {
		return result, nil
	}
	kind := "core_command"
	if strings.HasPrefix(request.EffectAuthority.CommandID, "cmd_manager_recovery_") {
		kind = "manager_recovery"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE worker_bindings SET authority_kind=?, authority_command_id=?, authority_epoch=? WHERE binding_id=?`, kind, request.EffectAuthority.CommandID, request.EffectAuthority.Epoch, request.BindingID); err != nil {
		return BindingRegistrationResult{}, err
	}
	return result, nil
}

// requireCurrentIncarnationTx refuses a member that was dismissed or whose
// epoch advanced since the incarnation was captured.
func requireCurrentIncarnationTx(ctx context.Context, tx *sql.Tx, memberID string, epoch int64) error {
	var status string
	var current int64
	err := tx.QueryRowContext(ctx, "SELECT status, authority_epoch FROM members WHERE member_id = ?", memberID).Scan(&status, &current)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrMemberDismissed
	}
	if err != nil {
		return fmt.Errorf("read member incarnation: %w", err)
	}
	if status != string(MemberActive) || current != epoch {
		return ErrMemberDismissed
	}
	return nil
}

func sameSubject(left, right *AgentSubject) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}
