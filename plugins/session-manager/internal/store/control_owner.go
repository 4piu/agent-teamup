package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// ControlOwner is a captured core native-writer claim, not session presence.
type ControlOwner struct {
	ControlMode        string `json:"control_mode"`
	ServiceID          string `json:"service_id"`
	EnablementRevision int64  `json:"enablement_revision"`
	BindingID          string `json:"binding_id"`
	AcquisitionID      string `json:"acquisition_id"`
	Revision           int64  `json:"revision"`
}

// ControlClaim retains the exact request before a possibly ambiguous POST.
// NativeExited is set only from controller-exit proof, never a journal result.
type ControlClaim struct {
	CommandID        string  `json:"command_id"`
	SubjectNamespace string  `json:"subject_namespace"`
	SubjectValue     string  `json:"subject_value"`
	DisplayName      string  `json:"display_name"`
	Description      *string `json:"description"`
	BindingID        string  `json:"binding_id"`
	AcquisitionID    string  `json:"acquisition_id"`
	ExpectedRevision int64   `json:"expected_revision"`
	// EffectEpoch is the core effect epoch of CommandID's authority, retained
	// with the exact request so a replay carries the same tuple.
	EffectEpoch  int64 `json:"effect_epoch"`
	NativeExited bool  `json:"native_exited"`
}

type ControlRelease struct {
	MemberID string       `json:"member_id"`
	Owner    ControlOwner `json:"owner"`
}

func AcquisitionID(journal Journal) string {
	return fmt.Sprintf("%s/%d", journal.CommandID, journal.TargetRevision+1)
}

func (s *Store) PrepareControlClaim(ctx context.Context, claim ControlClaim) (Binding, error) {
	if claim.ExpectedRevision < 0 || claim.EffectEpoch < 1 || claim.NativeExited || !validText(claim.DisplayName, 256) {
		return Binding{}, errors.New("invalid control claim")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, err
	}
	defer tx.Rollback()
	binding, err := getBindingTx(ctx, tx, claim.BindingID)
	if err != nil {
		return Binding{}, err
	}
	// A claim after the removal cutoff is an ordinary commit the fence refuses.
	if removalFenced(binding) {
		return Binding{}, ErrWorkerRemoving
	}
	journal, found, err := getJournalTx(ctx, tx, claim.CommandID)
	if err != nil {
		return Binding{}, err
	}
	if !found || journal.BindingID != binding.ID || AcquisitionID(journal) != claim.AcquisitionID ||
		(journal.Operation != "worker.spawn" && journal.Operation != "worker.enroll" && journal.Operation != "controller.acquire" && journal.Operation != "worker.clear") ||
		binding.SubjectNamespace != claim.SubjectNamespace || binding.NativeLocator != claim.SubjectValue {
		return Binding{}, ErrCommandConflict
	}
	if binding.PendingControlClaim != nil {
		old, _ := json.Marshal(binding.PendingControlClaim)
		wanted, _ := json.Marshal(claim)
		if !jsonEquivalent(old, wanted) {
			return Binding{}, ErrCommandConflict
		}
		return binding, nil
	}
	if binding.ActiveCommandID != claim.CommandID || journal.Terminal != "" {
		return Binding{}, ErrReserved
	}
	encoded, err := json.Marshal(claim)
	if err != nil {
		return Binding{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE bindings SET pending_control_claim=? WHERE id=?`, encoded, binding.ID); err != nil {
		return Binding{}, err
	}
	if err := tx.Commit(); err != nil {
		return Binding{}, err
	}
	return s.Get(ctx, binding.ID)
}

func (s *Store) RecordControlOwner(ctx context.Context, bindingID, acquisitionID, memberID string, owner ControlOwner) (Binding, error) {
	if !validControlOwner(owner) || owner.ControlMode != "managed" || owner.BindingID != bindingID || owner.AcquisitionID != acquisitionID || !validText(memberID, 132) {
		return Binding{}, errors.New("invalid control owner receipt")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, err
	}
	defer tx.Rollback()
	binding, err := getBindingTx(ctx, tx, bindingID)
	if err != nil {
		return Binding{}, err
	}
	if binding.ControlOwner != nil && *binding.ControlOwner == owner && binding.MemberID == memberID {
		return binding, nil
	}
	claim := binding.PendingControlClaim
	if claim == nil || claim.AcquisitionID != acquisitionID || owner.Revision != claim.ExpectedRevision+1 ||
		(binding.MemberID != "" && binding.MemberID != memberID) {
		return Binding{}, ErrCommandConflict
	}
	encoded, err := json.Marshal(owner)
	if err != nil {
		return Binding{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE bindings SET control_owner=?,member_id=?,pending_control_claim=NULL WHERE id=?`, encoded, memberID, bindingID); err != nil {
		return Binding{}, err
	}
	if err := tx.Commit(); err != nil {
		return Binding{}, err
	}
	return s.Get(ctx, bindingID)
}

func (s *Store) MarkControlClaimNativeExited(ctx context.Context, bindingID, acquisitionID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	binding, err := getBindingTx(ctx, tx, bindingID)
	if err != nil {
		return err
	}
	if binding.PendingControlClaim == nil || binding.PendingControlClaim.AcquisitionID != acquisitionID {
		return ErrCommandConflict
	}
	claim := *binding.PendingControlClaim
	claim.NativeExited = true
	encoded, err := json.Marshal(claim)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE bindings SET pending_control_claim=? WHERE id=?`, encoded, bindingID); err != nil {
		return err
	}
	return tx.Commit()
}

// ForgetControlClaim requires a definite core rejection or a newer ownership
// revision that makes a delayed request stale. An absent inspect is not proof.
func (s *Store) ForgetControlClaim(ctx context.Context, bindingID, acquisitionID string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE bindings SET pending_control_claim=NULL WHERE id=? AND json_extract(pending_control_claim,'$.acquisition_id')=?`, bindingID, acquisitionID)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return ErrCommandConflict
	}
	return nil
}

// PrepareControlRelease is called only after verified native termination. The
// caller supplies the captured old tuple, never a current-binding substitution.
func (s *Store) PrepareControlRelease(ctx context.Context, release ControlRelease) error {
	if !validControlOwner(release.Owner) || release.Owner.ControlMode != "managed" || !validText(release.MemberID, 132) {
		return errors.New("invalid captured control release")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	binding, err := getBindingTx(ctx, tx, release.Owner.BindingID)
	if err != nil {
		return err
	}
	if binding.ControlOwner == nil || *binding.ControlOwner != release.Owner || binding.MemberID != release.MemberID {
		return ErrRevision
	}
	if binding.PendingOwnerRelease != nil && *binding.PendingOwnerRelease != release {
		return ErrCommandConflict
	}
	encoded, err := json.Marshal(release)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE bindings SET pending_owner_release=? WHERE id=?`, encoded, binding.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ConfirmControlRelease(ctx context.Context, release ControlRelease) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	binding, err := getBindingTx(ctx, tx, release.Owner.BindingID)
	if err != nil {
		return err
	}
	if binding.PendingOwnerRelease == nil || *binding.PendingOwnerRelease != release || binding.ControlOwner == nil || *binding.ControlOwner != release.Owner {
		return ErrRevision
	}
	owner := release.Owner
	owner.ControlMode = "byoc"
	encoded, err := json.Marshal(owner)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE bindings SET control_owner=?,pending_owner_release=NULL WHERE id=?`, encoded, binding.ID); err != nil {
		return err
	}
	// A rejected exact enrollment did not adopt or attach the conversation.
	// Only a confirmed owner handback permits freeing its private reservation.
	journal, found, err := getJournalTx(ctx, tx, binding.OriginCommandID)
	if err != nil {
		return err
	}
	if found && journal.Operation == "worker.enroll" && journal.Terminal == "failed" && journal.CorrelationKey == "" &&
		binding.PendingControlClaim == nil && binding.BindingState == "failed" && binding.ControllerState == "none" {
		if err := releaseUnlaunchedOwnershipTx(ctx, tx, binding, binding.NativeLocator); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE bindings SET native_locator=NULL WHERE id=?`, binding.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) ListControlCleanup(ctx context.Context) ([]Binding, error) {
	rows, err := s.db.QueryContext(ctx, bindingSelect+` WHERE pending_owner_release IS NOT NULL OR json_extract(pending_control_claim,'$.native_exited')=1 ORDER BY created_at,id LIMIT 1000`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var bindings []Binding
	for rows.Next() {
		binding, err := scanBinding(rows)
		if err != nil {
			return nil, err
		}
		bindings = append(bindings, binding)
	}
	return bindings, rows.Err()
}

func validControlOwner(owner ControlOwner) bool {
	return (owner.ControlMode == "managed" || owner.ControlMode == "byoc") && validText(owner.ServiceID, 132) && owner.EnablementRevision > 0 &&
		validText(owner.BindingID, 128) && validText(owner.AcquisitionID, 256) && owner.Revision > 0
}
