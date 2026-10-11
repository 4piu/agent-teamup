package plugins

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/4piu/agent-teamup/internal/activity"
	"github.com/4piu/agent-teamup/internal/session"
)

const (
	DefaultWorkHoldPageLimit = 100
	MaxWorkHoldPageLimit     = 500
)

var (
	// ErrWorkHoldReleased refuses to reopen a released or tombstoned hold. It
	// grants no launch authority.
	ErrWorkHoldReleased = errors.New("work hold was released")
	// ErrWorkHoldInvalid rejects a malformed hold ID, limit or cursor.
	ErrWorkHoldInvalid = errors.New("invalid work-hold request")
)

// workHoldIDPattern is the frozen wire form: one kind prefix per episode kind,
// and acquisitions as the SHA-256 of their store ID because that ID has a '/'.
var workHoldIDPattern = regexp.MustCompile(`^(res:cmd_[A-Za-z0-9_-]{1,128}|(probe|launch):[A-Za-z0-9._~-]{1,200}|acq:[0-9a-f]{64}|ctl:ctl_[0123456789abcdefghjkmnpqrstvwxyz]{26})$`)

// WorkHold is one manager ownership episode. ReleasedAt is nil while open.
type WorkHold struct {
	ServiceID  string
	HoldID     string
	CreatedAt  time.Time
	ReleasedAt *time.Time
}

// WorkHoldPage is one keyset page of open holds. NextCursor is empty only on
// the last page.
type WorkHoldPage struct {
	Holds      []WorkHold
	NextCursor string
}

// reserveHold admits a hold creator through the activity gate. It must be
// called before repository.mu, and done must run after the creator's
// transaction commits or rolls back.
func (repository *ProjectRepository) reserveHold(ctx context.Context) (done func(), err error) {
	if repository.gate == nil {
		return func() {}, nil
	}
	reservation, err := repository.gate.Reserve(ctx)
	if errors.Is(err, activity.ErrDraining) {
		return nil, ErrEnablementDraining
	}
	if err != nil {
		return nil, err
	}
	return reservation.Done, nil
}

func (repository *ProjectRepository) authenticateWorkHoldService(ctx context.Context, credential session.Credential, serviceID string, finalizer bool) (ServiceSession, error) {
	authenticated, _, err := repository.authenticateService(ctx, credential, finalizer, false)
	if err != nil {
		return ServiceSession{}, err
	}
	if authenticated.ServiceID != serviceID {
		return ServiceSession{}, ErrEnablementForbidden
	}
	return authenticated, nil
}

// PutWorkHold opens a hold, or returns the open one. It reports whether this
// call created it. A released or tombstoned ID is ErrWorkHoldReleased.
func (repository *ProjectRepository) PutWorkHold(ctx context.Context, credential session.Credential, serviceID, holdID string) (WorkHold, bool, error) {
	if !workHoldIDPattern.MatchString(holdID) {
		return WorkHold{}, false, fmt.Errorf("%w: hold_id", ErrWorkHoldInvalid)
	}
	authenticated, err := repository.authenticateWorkHoldService(ctx, credential, serviceID, false)
	if err != nil {
		return WorkHold{}, false, err
	}
	releaseHold, err := repository.reserveHold(ctx)
	if err != nil {
		return WorkHold{}, false, err
	}
	defer releaseHold()
	var hold WorkHold
	created := false
	err = repository.withWorkHoldWrite(ctx, authenticated, false, func(tx *sql.Tx, now time.Time) error {
		existing, found, err := readWorkHold(ctx, tx, serviceID, holdID)
		if err != nil {
			return err
		}
		if found {
			if existing.ReleasedAt != nil {
				return ErrWorkHoldReleased
			}
			hold = existing
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO service_work_holds(service_id, hold_id, created_at_us) VALUES(?, ?, ?)`,
			serviceID, holdID, now.UnixMicro()); err != nil {
			return fmt.Errorf("open work hold: %w", err)
		}
		hold, created = WorkHold{ServiceID: serviceID, HoldID: holdID, CreatedAt: fromMicros(now.UnixMicro())}, true
		return nil
	})
	return hold, created, err
}

// DeleteWorkHold releases a hold. Releasing a released hold returns it
// unchanged. Releasing an absent ID records a tombstone, so a delayed PUT can
// never open it afterwards.
func (repository *ProjectRepository) DeleteWorkHold(ctx context.Context, credential session.Credential, serviceID, holdID string) (WorkHold, error) {
	if !workHoldIDPattern.MatchString(holdID) {
		return WorkHold{}, fmt.Errorf("%w: hold_id", ErrWorkHoldInvalid)
	}
	authenticated, err := repository.authenticateWorkHoldService(ctx, credential, serviceID, true)
	if err != nil {
		return WorkHold{}, err
	}
	var hold WorkHold
	err = repository.withWorkHoldWrite(ctx, authenticated, true, func(tx *sql.Tx, now time.Time) error {
		existing, found, err := readWorkHold(ctx, tx, serviceID, holdID)
		if err != nil {
			return err
		}
		micros := now.UnixMicro()
		switch {
		case found && existing.ReleasedAt != nil:
			hold = existing
			return nil
		case found:
			if _, err := tx.ExecContext(ctx, `UPDATE service_work_holds SET released_at_us = max(?, created_at_us)
WHERE service_id = ? AND hold_id = ? AND released_at_us IS NULL`, micros, serviceID, holdID); err != nil {
				return fmt.Errorf("release work hold: %w", err)
			}
		default:
			if _, err := tx.ExecContext(ctx, `INSERT INTO service_work_holds(service_id, hold_id, created_at_us, released_at_us) VALUES(?, ?, ?, ?)`,
				serviceID, holdID, micros, micros); err != nil {
				return fmt.Errorf("tombstone work hold: %w", err)
			}
		}
		hold, _, err = readWorkHold(ctx, tx, serviceID, holdID)
		return err
	})
	return hold, err
}

// ListWorkHolds returns one keyset page of open holds ordered by hold ID. The
// list is complete only when NextCursor is empty.
func (repository *ProjectRepository) ListWorkHolds(ctx context.Context, credential session.Credential, serviceID string, limit int, cursor string) (WorkHoldPage, error) {
	if limit == 0 {
		limit = DefaultWorkHoldPageLimit
	}
	if limit < 1 || limit > MaxWorkHoldPageLimit {
		return WorkHoldPage{}, fmt.Errorf("%w: limit", ErrWorkHoldInvalid)
	}
	after := ""
	if cursor != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || !workHoldIDPattern.Match(decoded) {
			return WorkHoldPage{}, fmt.Errorf("%w: cursor", ErrWorkHoldInvalid)
		}
		after = string(decoded)
	}
	if _, err := repository.authenticateWorkHoldService(ctx, credential, serviceID, false); err != nil {
		return WorkHoldPage{}, err
	}
	rows, err := repository.store.DB().QueryContext(ctx, `SELECT hold_id, created_at_us FROM service_work_holds
WHERE service_id = ? AND released_at_us IS NULL AND hold_id > ?
ORDER BY hold_id LIMIT ?`, serviceID, after, limit+1)
	if err != nil {
		return WorkHoldPage{}, fmt.Errorf("list work holds: %w", err)
	}
	defer rows.Close()
	page := WorkHoldPage{Holds: []WorkHold{}}
	for rows.Next() {
		var holdID string
		var created int64
		if err := rows.Scan(&holdID, &created); err != nil {
			return WorkHoldPage{}, err
		}
		page.Holds = append(page.Holds, WorkHold{ServiceID: serviceID, HoldID: holdID, CreatedAt: fromMicros(created)})
	}
	if err := rows.Err(); err != nil {
		return WorkHoldPage{}, err
	}
	if len(page.Holds) > limit {
		page.Holds = page.Holds[:limit]
		page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(page.Holds[limit-1].HoldID))
	}
	return page, nil
}

func (repository *ProjectRepository) withWorkHoldWrite(ctx context.Context, authenticated ServiceSession, finalizer bool, operation func(*sql.Tx, time.Time) error) error {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	if repository.draining && !finalizer {
		return ErrEnablementDraining
	}
	now := repository.now().UTC()
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := verifyCurrentServiceSession(ctx, tx, repository.serverInstanceID, authenticated, now); err != nil {
		return err
	}
	if err := operation(tx, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit work hold: %w", err)
	}
	return nil
}

func readWorkHold(ctx context.Context, tx *sql.Tx, serviceID, holdID string) (WorkHold, bool, error) {
	var created int64
	var released sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT created_at_us, released_at_us FROM service_work_holds WHERE service_id = ? AND hold_id = ?`,
		serviceID, holdID).Scan(&created, &released)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkHold{}, false, nil
	}
	if err != nil {
		return WorkHold{}, false, fmt.Errorf("read work hold: %w", err)
	}
	hold := WorkHold{ServiceID: serviceID, HoldID: holdID, CreatedAt: fromMicros(created)}
	if released.Valid {
		at := fromMicros(released.Int64)
		hold.ReleasedAt = &at
	}
	return hold, true, nil
}

func fromMicros(micros int64) time.Time { return time.UnixMicro(micros).UTC() }
