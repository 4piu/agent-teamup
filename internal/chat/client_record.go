package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
)

const MaxClientRecordBytes = 65536

var ErrClientRecordTooLarge = errors.New("client record exceeds the room's byte limit")

// ClientRecord is opaque: Body is never interpreted by the room.
type ClientRecord struct {
	Revision int64
	Body     []byte
}

func requireRecordAgent(ctx context.Context, db queryer, memberID string) error {
	var found int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM agent_members a JOIN members m USING(member_id) WHERE a.member_id=? AND m.status='active'`, memberID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func readClientRecord(ctx context.Context, db queryer, memberID string) (ClientRecord, error) {
	var record ClientRecord
	err := db.QueryRowContext(ctx, `SELECT revision,body FROM client_records WHERE member_id=?`, memberID).Scan(&record.Revision, &record.Body)
	if errors.Is(err, sql.ErrNoRows) {
		return ClientRecord{}, nil
	}
	if err != nil {
		return ClientRecord{}, fmt.Errorf("read client record: %w", err)
	}
	return record, nil
}

func (r *Repository) GetClientRecord(ctx context.Context, memberID string) (ClientRecord, error) {
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ClientRecord{}, err
	}
	defer tx.Rollback()
	if err = requireRecordAgent(ctx, tx, memberID); err != nil {
		return ClientRecord{}, err
	}
	record, err := readClientRecord(ctx, tx, memberID)
	if err != nil {
		return ClientRecord{}, err
	}
	return record, tx.Commit()
}

func (r *Repository) CompareAndSetClientRecord(ctx context.Context, memberID string, expected int64, body []byte) (ClientRecord, error) {
	if expected < 0 || expected == math.MaxInt64 {
		return ClientRecord{}, fmt.Errorf("%w: invalid record revision", ErrInvalidRequest)
	}
	if len(body) > MaxClientRecordBytes {
		return ClientRecord{}, ErrClientRecordTooLarge
	}
	if !json.Valid(body) {
		return ClientRecord{}, fmt.Errorf("%w: record must be valid JSON", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var record ClientRecord
	conflict := false
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := requireRecordAgent(ctx, tx, memberID); err != nil {
			return err
		}
		var result sql.Result
		var err error
		if expected == 0 {
			result, err = tx.ExecContext(ctx, `INSERT INTO client_records(member_id,revision,body) VALUES(?,1,?) ON CONFLICT(member_id) DO NOTHING`, memberID, body)
		} else {
			result, err = tx.ExecContext(ctx, `UPDATE client_records SET body=?,revision=revision+1 WHERE member_id=? AND revision=?`, body, memberID, expected)
		}
		if err != nil {
			return fmt.Errorf("write client record: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		record, err = readClientRecord(ctx, tx, memberID)
		if err != nil {
			return err
		}
		conflict = changed == 0
		return nil
	})
	if err == nil && conflict {
		err = ErrStaleRevision
	}
	return record, err
}
