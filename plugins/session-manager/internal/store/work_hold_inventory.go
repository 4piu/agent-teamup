package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// The read-only accessors below serve work-hold reconciliation. They are
// inventory, never launch or finish authority.

// ListUnsettledReservations returns reservations whose effect may have begun
// and is not proven settled: launch_attempted and launch_unresolved.
func (s *Store) ListUnsettledReservations(ctx context.Context) ([]BindingReservation, error) {
	return s.listReservations(ctx, ` WHERE state IN ('launch_attempted','launch_unresolved') ORDER BY created_at,command_id`, nil)
}

// ListUnsettledProbes returns probe attempts not proven settled: attempted
// and unresolved.
func (s *Store) ListUnsettledProbes(ctx context.Context) ([]ProbeAttempt, error) {
	rows, err := s.db.QueryContext(ctx, probeSelect+` WHERE state IN ('attempted','unresolved') ORDER BY started_at,probe_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]ProbeAttempt, 0)
	for rows.Next() {
		probe, err := scanProbe(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, probe)
	}
	return result, rows.Err()
}

// WorkerLaunchAttempt reads one attempt in any state. found is false when no
// row exists.
func (s *Store) WorkerLaunchAttempt(ctx context.Context, attemptID string) (WorkerLaunchAttempt, bool, error) {
	var attempt WorkerLaunchAttempt
	var encoded []byte
	err := s.db.QueryRowContext(ctx, `SELECT attempt_id,binding_id,command_id,purpose,state,process_evidence FROM worker_launch_attempts WHERE attempt_id=?`, attemptID).
		Scan(&attempt.ID, &attempt.BindingID, &attempt.CommandID, &attempt.Purpose, &attempt.State, &encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkerLaunchAttempt{}, false, nil
	}
	if err != nil {
		return WorkerLaunchAttempt{}, false, err
	}
	return attempt, true, nil
}

// ReferencedAcquisitionIDs returns, in one read transaction, every
// acquisition the store still refers to: an unexited native process, a pending
// control claim, a pending owner release, a managed control owner, or a
// journal that has not reached a terminal result. An acquisition missing from
// this set has no live process, no pending core obligation and no active
// command.
func (s *Store) ReferencedAcquisitionIDs(ctx context.Context) (map[string]bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck -- read-only
	referenced := map[string]bool{}
	add := func(id string) {
		if id != "" {
			referenced[id] = true
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT acquisition_id FROM native_processes WHERE exited=0`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		add(id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT control_owner,pending_control_claim,pending_owner_release FROM bindings
WHERE control_owner IS NOT NULL OR pending_control_claim IS NOT NULL OR pending_owner_release IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var ownerJSON, claimJSON, releaseJSON []byte
		if err := rows.Scan(&ownerJSON, &claimJSON, &releaseJSON); err != nil {
			rows.Close()
			return nil, err
		}
		if len(ownerJSON) > 0 {
			var owner ControlOwner
			if err := json.Unmarshal(ownerJSON, &owner); err != nil {
				rows.Close()
				return nil, fmt.Errorf("decode control owner: %w", err)
			}
			if owner.ControlMode == "managed" {
				add(owner.AcquisitionID)
			}
		}
		if len(claimJSON) > 0 {
			var claim ControlClaim
			if err := json.Unmarshal(claimJSON, &claim); err != nil {
				rows.Close()
				return nil, fmt.Errorf("decode control claim: %w", err)
			}
			add(claim.AcquisitionID)
		}
		if len(releaseJSON) > 0 {
			var release ControlRelease
			if err := json.Unmarshal(releaseJSON, &release); err != nil {
				rows.Close()
				return nil, fmt.Errorf("decode owner release: %w", err)
			}
			add(release.Owner.AcquisitionID)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT command_id,target_revision FROM journals WHERE terminal=''`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var journal Journal
		if err := rows.Scan(&journal.CommandID, &journal.TargetRevision); err != nil {
			rows.Close()
			return nil, err
		}
		add(AcquisitionID(journal))
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return referenced, nil
}

// RecognizedAcquisitionIDs returns the acquisition of every journal this
// store has ever recorded. Journals are never deleted, so an acquisition
// outside this set has no local source and is unknown here.
func (s *Store) RecognizedAcquisitionIDs(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT command_id,target_revision FROM journals`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	recognized := map[string]bool{}
	for rows.Next() {
		var journal Journal
		if err := rows.Scan(&journal.CommandID, &journal.TargetRevision); err != nil {
			return nil, err
		}
		recognized[AcquisitionID(journal)] = true
	}
	return recognized, rows.Err()
}

// ListUnfinishedRecoveryJournals returns the command IDs of automatic
// recoveries whose journal has no terminal. Each owes the reservation hold
// the core's recovery authority names.
func (s *Store) ListUnfinishedRecoveryJournals(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT command_id FROM journals WHERE origin=? AND terminal='' ORDER BY created_at,command_id`, JournalOriginManagerRecovery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	commands := make([]string, 0)
	for rows.Next() {
		var command string
		if err := rows.Scan(&command); err != nil {
			return nil, err
		}
		commands = append(commands, command)
	}
	return commands, rows.Err()
}
