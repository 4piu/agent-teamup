package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

// WorkerLaunchAttempt closes the process-start/crash gap for journal-first
// workers and read-only restart inspection. A transferred attempt is owned by
// native_processes; an unresolved one remains a P3 cleanup obligation.
type WorkerLaunchAttempt struct {
	ID, BindingID, CommandID, Purpose, State string
	ProcessEvidence                          *nativeprocess.Identity
}

func (s *Store) BeginWorkerLaunch(ctx context.Context, bindingID, commandID, purpose string) (WorkerLaunchAttempt, ReservationAttempt, error) {
	owner, err := newReservationAttempt()
	if err != nil {
		return WorkerLaunchAttempt{}, ReservationAttempt{}, err
	}
	if purpose != "worker" && purpose != "inspection" {
		return WorkerLaunchAttempt{}, ReservationAttempt{}, ErrCommandConflict
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WorkerLaunchAttempt{}, ReservationAttempt{}, err
	}
	defer tx.Rollback()
	b, err := getBindingTx(ctx, tx, bindingID)
	if err != nil {
		return WorkerLaunchAttempt{}, ReservationAttempt{}, err
	}
	// Removal admission is the creator cutoff: creators captured before it
	// stay evidence obligations, and no new one starts after it.
	if removalFenced(b) {
		return WorkerLaunchAttempt{}, ReservationAttempt{}, ErrWorkerRemoving
	}
	if tombstoned, err := bindingTombstonedTx(ctx, tx, bindingID); err != nil {
		return WorkerLaunchAttempt{}, ReservationAttempt{}, err
	} else if tombstoned {
		return WorkerLaunchAttempt{}, ReservationAttempt{}, ErrWorkerRemoving
	}
	j, found, err := getJournalTx(ctx, tx, commandID)
	if err != nil {
		return WorkerLaunchAttempt{}, ReservationAttempt{}, err
	}
	if !found || j.BindingID != b.ID || (purpose == "worker" && (b.ActiveCommandID != commandID || j.Terminal != "")) {
		return WorkerLaunchAttempt{}, ReservationAttempt{}, ErrPhase
	}
	var pending int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM worker_launch_attempts WHERE binding_id=? AND state IN ('attempted','unresolved')`, bindingID).Scan(&pending); err != nil {
		return WorkerLaunchAttempt{}, ReservationAttempt{}, err
	}
	if pending != 0 {
		return WorkerLaunchAttempt{}, ReservationAttempt{}, ErrAlreadyAcquired
	}
	var entropy [16]byte
	if _, err = rand.Read(entropy[:]); err != nil {
		return WorkerLaunchAttempt{}, ReservationAttempt{}, err
	}
	a := WorkerLaunchAttempt{ID: "wla_" + hex.EncodeToString(entropy[:]), BindingID: bindingID, CommandID: commandID, Purpose: purpose, State: "attempted"}
	_, err = tx.ExecContext(ctx, `INSERT INTO worker_launch_attempts(attempt_id,binding_id,command_id,purpose,owner_nonce,state,started_at) VALUES(?,?,?,?,?,'attempted',?)`, a.ID, bindingID, commandID, purpose, owner.nonce, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return WorkerLaunchAttempt{}, ReservationAttempt{}, err
	}
	if err = tx.Commit(); err != nil {
		return WorkerLaunchAttempt{}, ReservationAttempt{}, err
	}
	return a, owner, nil
}

func (s *Store) RecordWorkerLaunchProcess(ctx context.Context, id string, owner ReservationAttempt, identity nativeprocess.Identity) error {
	if !identity.Valid() || owner.recovery {
		return ErrPhase
	}
	encoded, err := json.Marshal(identity)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `UPDATE worker_launch_attempts SET process_evidence=? WHERE attempt_id=? AND owner_nonce=? AND state='attempted' AND (process_evidence IS NULL OR process_evidence=?)`, encoded, id, owner.nonce, encoded)
	return requireLaunchUpdate(result, err)
}

func requireLaunchUpdate(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrPhase
	}
	return nil
}

// Finishing never proves a native operation result: closed proves only exact
// process/group absence. Startup observation has its own evidence-only method.
func (s *Store) FinishWorkerLaunch(ctx context.Context, id string, owner ReservationAttempt, absent *nativeprocess.Identity) error {
	return s.finishWorkerLaunch(ctx, id, owner.nonce, absent)
}

type WorkerLaunchRecovery struct {
	Attempt WorkerLaunchAttempt
	Owner   ReservationAttempt
}

// Once per opened Store, before command admission; rotated capabilities allow
// only finishing by observation, never capturing or transferring ownership.
func (s *Store) ClaimWorkerLaunchRecovery(ctx context.Context) ([]WorkerLaunchRecovery, error) {
	var result []WorkerLaunchRecovery
	s.workerLaunchRecoveryOnce.Do(func() {
		attempts, err := s.ListWorkerLaunchAttempts(ctx)
		if err != nil {
			s.workerLaunchRecoveryErr = err
			return
		}
		for _, a := range attempts {
			if a.State != "attempted" {
				continue
			}
			owner, err := newReservationAttempt()
			if err != nil {
				s.workerLaunchRecoveryErr = err
				return
			}
			owner.recovery = true
			_, err = s.db.ExecContext(ctx, `UPDATE worker_launch_attempts SET owner_nonce=? WHERE attempt_id=? AND state='attempted'`, owner.nonce, a.ID)
			if err != nil {
				s.workerLaunchRecoveryErr = err
				return
			}
			result = append(result, WorkerLaunchRecovery{Attempt: a, Owner: owner})
		}
	})
	return result, s.workerLaunchRecoveryErr
}

func (s *Store) finishWorkerLaunch(ctx context.Context, id, ownerNonce string, absent *nativeprocess.Identity) error {
	state := "unresolved"
	var encoded []byte
	var err error
	if absent != nil {
		if !absent.Valid() {
			return ErrPhase
		}
		state = "closed"
		encoded, err = json.Marshal(absent)
		if err != nil {
			return err
		}
	}
	if ownerNonce == "" {
		return ErrPhase
	}
	result, err := s.db.ExecContext(ctx, `UPDATE worker_launch_attempts SET state=? WHERE attempt_id=? AND state='attempted' AND owner_nonce=? AND (? IS NULL OR process_evidence=?)`, state, id, ownerNonce, encoded, encoded)
	return requireLaunchUpdate(result, err)
}

func transferWorkerLaunchTx(ctx context.Context, tx *sql.Tx, id string, owner ReservationAttempt, bindingID, commandID string, identity nativeprocess.Identity) error {
	if owner.recovery {
		return ErrPhase
	}
	encoded, err := json.Marshal(identity)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE worker_launch_attempts SET state='transferred' WHERE attempt_id=? AND owner_nonce=? AND binding_id=? AND command_id=? AND purpose='worker' AND state IN ('attempted','transferred') AND process_evidence=?`, id, owner.nonce, bindingID, commandID, encoded)
	return requireLaunchUpdate(result, err)
}

func (s *Store) ListWorkerLaunchAttempts(ctx context.Context) ([]WorkerLaunchAttempt, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT attempt_id,binding_id,command_id,purpose,state,process_evidence FROM worker_launch_attempts WHERE state IN ('attempted','unresolved') ORDER BY started_at,attempt_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []WorkerLaunchAttempt
	for rows.Next() {
		var a WorkerLaunchAttempt
		var encoded []byte
		if err := rows.Scan(&a.ID, &a.BindingID, &a.CommandID, &a.Purpose, &a.State, &encoded); err != nil {
			return nil, err
		}
		if len(encoded) > 0 {
			a.ProcessEvidence = &nativeprocess.Identity{}
			if err := json.Unmarshal(encoded, a.ProcessEvidence); err != nil {
				return nil, err
			}
			if !a.ProcessEvidence.Valid() {
				return nil, errors.New("invalid worker launch process evidence")
			}
		}
		result = append(result, a)
	}
	return result, errors.Join(rows.Err(), rows.Close())
}
