package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// AllocateProjectSequence returns the next project sequence inside the
// caller's write transaction. It becomes visible only when that transaction
// commits.
func AllocateProjectSequence(ctx context.Context, tx *sql.Tx) (int64, error) {
	var sequence int64
	if err := tx.QueryRowContext(ctx, `UPDATE project_sequence
SET next = next + 1 WHERE singleton = 1 RETURNING next - 1`).Scan(&sequence); err != nil {
		return 0, fmt.Errorf("allocate project sequence: %w", err)
	}
	return sequence, nil
}

type sequenceQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// ProjectSequenceWatermark reads the committed high mark. Callers needing a
// consistent view pass the same read transaction used for the bounded data.
func ProjectSequenceWatermark(ctx context.Context, q sequenceQuerier) (int64, error) {
	var watermark int64
	if err := q.QueryRowContext(ctx, `SELECT next - 1 FROM project_sequence WHERE singleton = 1`).Scan(&watermark); err != nil {
		return 0, fmt.Errorf("read project sequence watermark: %w", err)
	}
	return watermark, nil
}

func ProjectSequenceFloor(ctx context.Context, q sequenceQuerier) (int64, error) {
	var floor int64
	if err := q.QueryRowContext(ctx, `SELECT floor FROM project_sequence WHERE singleton = 1`).Scan(&floor); err != nil {
		return 0, fmt.Errorf("read project sequence floor: %w", err)
	}
	return floor, nil
}

func RaiseProjectSequenceFloor(ctx context.Context, tx *sql.Tx, floor int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE project_sequence SET floor=max(floor, ?) WHERE singleton=1`, floor)
	if err != nil {
		return fmt.Errorf("raise project sequence floor: %w", err)
	}
	return nil
}
