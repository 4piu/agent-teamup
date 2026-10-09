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

// ProbeAttempt owns a discovery-only controller, never a native conversation.
// It has no member, command, binding or core effect authority.
type ProbeAttempt struct {
	ID, AdapterID, State string
	ProcessEvidence      *nativeprocess.Identity
	StartedAt, UpdatedAt time.Time
}

// BeginProbe persists the attempt before the process may be launched. A new
// probe is a new observation, never a replay of an unresolved attempt.
func (s *Store) BeginProbe(ctx context.Context, adapterID string) (ProbeAttempt, error) {
	if !tokenPattern.MatchString(adapterID) {
		return ProbeAttempt{}, errors.New("invalid probe adapter")
	}
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return ProbeAttempt{}, err
	}
	id := "prb_" + hex.EncodeToString(entropy[:])
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `INSERT INTO probe_attempts(probe_id,adapter_id,state,started_at,updated_at) VALUES(?,?,'attempted',?,?)`, id, adapterID, stamp, stamp)
	if err != nil {
		return ProbeAttempt{}, err
	}
	return ProbeAttempt{ID: id, AdapterID: adapterID, State: "attempted", StartedAt: now, UpdatedAt: now}, nil
}

func (s *Store) RecordProbeProcess(ctx context.Context, probeID string, identity nativeprocess.Identity) error {
	if !identity.Valid() {
		return errors.New("invalid probe process identity")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	p, err := probeTx(ctx, tx, probeID)
	if err != nil {
		return err
	}
	if p.State != "attempted" {
		return ErrPhase
	}
	if p.ProcessEvidence != nil {
		if *p.ProcessEvidence == identity {
			return nil
		}
		return ErrCommandConflict
	}
	encoded, err := json.Marshal(identity)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE probe_attempts SET process_evidence=?,updated_at=? WHERE probe_id=?`, encoded, time.Now().UTC().Format(time.RFC3339Nano), probeID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// FinishProbe accepts only exact-identity absence evidence as proof of closure.
// Missing capture, failed Close, and a live process all stay unresolved. P3 may
// later prove cleanup separately without rewriting this attempt's outcome.
func (s *Store) FinishProbe(ctx context.Context, probeID string, absent *nativeprocess.Identity) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	p, err := probeTx(ctx, tx, probeID)
	if err != nil {
		return err
	}
	state := "unresolved"
	if absent != nil {
		if p.ProcessEvidence == nil || *p.ProcessEvidence != *absent {
			return ErrCommandConflict
		}
		state = "closed"
	}
	if p.State != "attempted" {
		if p.State == state {
			return nil
		}
		return ErrPhase
	}
	_, err = tx.ExecContext(ctx, `UPDATE probe_attempts SET state=?,updated_at=? WHERE probe_id=?`, state, time.Now().UTC().Format(time.RFC3339Nano), probeID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ProbeAttempt(ctx context.Context, probeID string) (ProbeAttempt, error) {
	return scanProbe(s.db.QueryRowContext(ctx, probeSelect+` WHERE probe_id=?`, probeID))
}

func (s *Store) ListAttemptedProbes(ctx context.Context) ([]ProbeAttempt, error) {
	rows, err := s.db.QueryContext(ctx, probeSelect+` WHERE state='attempted' ORDER BY started_at,probe_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]ProbeAttempt, 0)
	for rows.Next() {
		p, err := scanProbe(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, p)
	}
	return result, rows.Err()
}

func probeTx(ctx context.Context, tx *sql.Tx, probeID string) (ProbeAttempt, error) {
	return scanProbe(tx.QueryRowContext(ctx, probeSelect+` WHERE probe_id=?`, probeID))
}

const probeSelect = `SELECT probe_id,adapter_id,state,process_evidence,started_at,updated_at FROM probe_attempts`

func scanProbe(row scanner) (ProbeAttempt, error) {
	var p ProbeAttempt
	var encoded []byte
	var started, updated string
	if err := row.Scan(&p.ID, &p.AdapterID, &p.State, &encoded, &started, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ProbeAttempt{}, ErrNotFound
		}
		return ProbeAttempt{}, err
	}
	var err error
	p.StartedAt, err = time.Parse(time.RFC3339Nano, started)
	if err != nil {
		return ProbeAttempt{}, err
	}
	p.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return ProbeAttempt{}, err
	}
	if encoded != nil {
		var identity nativeprocess.Identity
		if err := json.Unmarshal(encoded, &identity); err != nil {
			return ProbeAttempt{}, err
		}
		if !identity.Valid() {
			return ProbeAttempt{}, errors.New("invalid stored probe process identity")
		}
		p.ProcessEvidence = &identity
	}
	return p, nil
}
