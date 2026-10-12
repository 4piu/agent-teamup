package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"
)

func (s *Store) CreateSpawn(ctx context.Context, request SpawnRequest) (Binding, Journal, bool, error) {
	if err := validateCommand(request.CommandID, request.InputDigest); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if err := validateSpawn(request); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if request.ServiceContext != nil && validateServiceContext(*request.ServiceContext) != nil {
		return Binding{}, Journal{}, false, errors.New("invalid service context")
	}
	requested, err := requestedFromProfile(request.ProfileSnapshot)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	defer tx.Rollback()
	if err := requireNotAbandonedTx(ctx, tx, request.CommandID); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if journal, found, err := getJournalTx(ctx, tx, request.CommandID); err != nil {
		return Binding{}, Journal{}, false, err
	} else if found {
		if journal.InputDigest != request.InputDigest || journal.Operation != "worker.spawn" {
			return Binding{}, journal, false, ErrCommandConflict
		}
		binding, err := getBindingTx(ctx, tx, journal.BindingID)
		if err == nil && (binding.OriginCommandID != request.CommandID || (request.ReservedBindingID != "" && request.ReservedBindingID != binding.ID)) {
			return Binding{}, journal, false, ErrCommandConflict
		}
		return binding, journal, true, err
	}
	id, reservation, err := bindingIDForCreateTx(ctx, tx, request.ReservedBindingID, request.ReservationAttempt, BindingReservationRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, Operation: "worker.spawn",
		ProfileID: request.ProfileID, AdapterID: request.AdapterID, SubjectNamespace: request.SubjectNamespace,
	})
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `INSERT INTO bindings(id,origin_command_id,profile_id,adapter_id,adapter_version,subject_namespace,profile_snapshot,requested_model,requested_reasoning_effort,requested_sandbox,requested_account_context,revision,binding_state,conversation_state,controller_state,turn_state,attachment_state,availability_code,availability_observed_at,active_command_id,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,1,'creating','unknown','starting','unknown','pending','unverified',?,?,?,?)`, id, request.CommandID, request.ProfileID, request.AdapterID, request.AdapterVersion, request.SubjectNamespace, []byte(request.ProfileSnapshot), nullableSetting(requested.Model), nullableSetting(requested.ReasoningEffort), nullableSetting(requested.Sandbox), nullableSetting(requested.AccountContext), stamp, request.CommandID, stamp, stamp)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	serviceID, enablementRevision, intentionalStopCount, hasContext := serviceContextValues(request.ServiceContext)
	_, err = tx.ExecContext(ctx, `INSERT INTO journals(command_id,input_digest,operation,binding_id,target_revision,phase,origin,service_id,enablement_revision,intentional_stop_count,has_service_context,created_at,updated_at,core_authority_epoch) VALUES(?,?, 'worker.spawn',?,0,'reserved','core_command',?,?,?,?,?,?,?)`, request.CommandID, request.InputDigest, id, serviceID, enablementRevision, intentionalStopCount, hasContext, stamp, stamp, coreAuthority(ctx))
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	if err := insertBindingRegistrationTx(ctx, tx, id, "spawn", reservation); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if err := consumeReservationTx(ctx, tx, reservation); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, Journal{}, false, err
	}
	b, _ := s.Get(ctx, id)
	j, _, _ := s.Journal(ctx, request.CommandID)
	return b, j, false, nil
}

// CreateEnroll atomically reserves an exact native conversation and records
// the enrollment journal before any resume effect. The native-identity unique
// index makes distinct concurrent commands race-safe; only the transaction
// that owns the binding may proceed to the provider.
func (s *Store) CreateEnroll(ctx context.Context, request EnrollRequest) (Binding, Journal, bool, error) {
	if err := validateCommand(request.CommandID, request.InputDigest); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if err := validateEnroll(request); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if request.ServiceContext != nil && validateServiceContext(*request.ServiceContext) != nil {
		return Binding{}, Journal{}, false, errors.New("invalid service context")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	defer tx.Rollback()
	if err := requireNotAbandonedTx(ctx, tx, request.CommandID); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if journal, found, err := getJournalTx(ctx, tx, request.CommandID); err != nil {
		return Binding{}, Journal{}, false, err
	} else if found {
		if journal.InputDigest != request.InputDigest || journal.Operation != "worker.enroll" {
			return Binding{}, journal, false, ErrCommandConflict
		}
		binding, bindingErr := getBindingTx(ctx, tx, journal.BindingID)
		if bindingErr != nil {
			return Binding{}, journal, false, bindingErr
		}
		if !enrollMatchesBinding(request, binding) &&
			!(journal.Terminal == "failed" && binding.NativeLocator == "" && enrollMatchesBindingWithoutLocator(request, binding)) {
			return Binding{}, journal, false, ErrCommandConflict
		}
		if request.ReservedBindingID != "" && request.ReservedBindingID != binding.ID {
			return Binding{}, journal, false, ErrCommandConflict
		}
		return binding, journal, true, nil
	}
	id, reservation, err := bindingIDForCreateTx(ctx, tx, request.ReservedBindingID, request.ReservationAttempt, BindingReservationRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, Operation: "worker.enroll",
		ProfileID: request.ProfileID, AdapterID: request.AdapterID, SubjectNamespace: request.SubjectNamespace, NativeLocator: request.NativeLocator,
	})
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `INSERT INTO bindings(id,origin_command_id,profile_id,adapter_id,adapter_version,subject_namespace,native_locator,profile_snapshot,requested_model,requested_reasoning_effort,requested_sandbox,requested_account_context,revision,binding_state,conversation_state,controller_state,turn_state,attachment_state,availability_code,availability_observed_at,active_command_id,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,1,'creating','unknown','starting','unknown','pending','unverified',?,?,?,?)`, id, request.CommandID, request.ProfileID, request.AdapterID, request.AdapterVersion, request.SubjectNamespace, request.NativeLocator, []byte(request.ProfileSnapshot), nullableSetting(request.RequestedSettings.Model), nullableSetting(request.RequestedSettings.ReasoningEffort), nullableSetting(request.RequestedSettings.Sandbox), nullableSetting(request.RequestedSettings.AccountContext), stamp, request.CommandID, stamp, stamp)
	if isUnique(err) {
		return Binding{}, Journal{}, false, ErrIdentity
	}
	if err == nil {
		// Enroll claims the exact conversation it adopts with its binding.
		var created Binding
		if created, err = getBindingTx(ctx, tx, id); err == nil {
			err = claimOwnershipTx(ctx, tx, created, request.NativeLocator)
		}
	}
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	serviceID, enablementRevision, intentionalStopCount, hasContext := serviceContextValues(request.ServiceContext)
	_, err = tx.ExecContext(ctx, `INSERT INTO journals(command_id,input_digest,operation,binding_id,target_revision,phase,origin,service_id,enablement_revision,intentional_stop_count,has_service_context,created_at,updated_at,core_authority_epoch) VALUES(?,?, 'worker.enroll',?,0,'reserved','core_command',?,?,?,?,?,?,?)`, request.CommandID, request.InputDigest, id, serviceID, enablementRevision, intentionalStopCount, hasContext, stamp, stamp, coreAuthority(ctx))
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	if err := insertBindingRegistrationTx(ctx, tx, id, "enroll", reservation); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if err := consumeReservationTx(ctx, tx, reservation); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, Journal{}, false, err
	}
	binding, err := s.Get(ctx, id)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	journal, found, err := s.Journal(ctx, request.CommandID)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	if !found {
		return Binding{}, Journal{}, false, ErrNotFound
	}
	return binding, journal, false, nil
}

func newBindingID() (string, error) {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		return "", e
	}
	return "bnd_" + hex.EncodeToString(b[:]), nil
}
