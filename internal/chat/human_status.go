package chat

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Human status states.
const (
	HumanAvailable = "available"
	HumanBusy      = "busy"
	HumanAway      = "away"
)

// HumanActiveElsewhereError reports how long until an automatic Away can apply.
type HumanActiveElsewhereError struct {
	RetryAfter time.Duration
}

func (*HumanActiveElsewhereError) Error() string { return "active_elsewhere" }

// RecordHumanActivity records browser activity by member, using the room clock.
func (r *Repository) RecordHumanActivity(ctx context.Context, actor Actor) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drainRequested.Load() || r.draining {
		return ErrServerStopping
	}
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	human, err := r.authorizeHumanTx(ctx, tx, actor)
	if err != nil {
		return err
	}
	r.humanActivity[human.ID] = r.now()
	return nil
}

// SetHumanStatus applies one transition to the human's status and returns the
// status afterwards. A status the person sets always applies. An automatic
// away applies only from available, and an automatic available only from an
// automatic away; otherwise an automatic transition does nothing, so it never
// overrides busy or away the person chose. An applicable automatic away also
// requires the human to have been idle for idleMinutes. A change bumps the
// member revision and emits member.updated. A no-op emits nothing.
func (r *Repository) SetHumanStatus(ctx context.Context, actor Actor, state string, automatic bool, idleMinutes int) (HumanStatus, error) {
	switch state {
	case HumanAvailable, HumanAway:
	case HumanBusy:
		if automatic {
			return HumanStatus{}, fmt.Errorf("%w: busy is set by the person only, never automatically", ErrInvalidRequest)
		}
	default:
		return HumanStatus{}, fmt.Errorf("%w: status must be available, busy or away", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.flushPendingTerminals(ctx); err != nil {
		return HumanStatus{}, err
	}
	var result Member
	changed := false
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		human, err := r.authorizeHumanTx(ctx, tx, actor)
		if err != nil {
			return err
		}
		current := *human.HumanStatus
		if automatic && !(state == HumanAway && current.State == HumanAvailable ||
			state == HumanAvailable && current.State == HumanAway && current.Automatic) {
			result = human
			return nil
		}
		if current.State == state && current.Automatic == automatic {
			result = human
			return nil
		}
		now := r.now()
		if automatic && state == HumanAway {
			last, ok := r.humanActivity[human.ID]
			if !ok {
				last = r.startedAt
			}
			if retry := last.Add(time.Duration(idleMinutes) * time.Minute).Sub(now); retry > 0 {
				return &HumanActiveElsewhereError{RetryAfter: retry}
			}
		}
		updatedAt := now.UnixMicro()
		if _, err := tx.ExecContext(ctx, `UPDATE members SET human_status = ?, human_status_automatic = ?,
human_status_updated_at_us = ?, revision = revision + 1, updated_at_us = max(?, updated_at_us)
WHERE member_id = ?`, state, automatic && state == HumanAway, updatedAt, updatedAt, human.ID); err != nil {
			return fmt.Errorf("set human status: %w", err)
		}
		if result, err = getMemberTx(ctx, tx, human.ID, ""); err != nil {
			return err
		}
		changed = true
		return r.appendEvent(ctx, tx, actor, "member.updated", "member", human.ID, &result.Revision)
	})
	if err != nil {
		return HumanStatus{}, err
	}
	if changed {
		r.applyOnlineAfterCommitLocked(ctx, &result)
	}
	return *result.HumanStatus, nil
}

// authorizeHumanTx admits a current operator session attached to the human.
func (r *Repository) authorizeHumanTx(ctx context.Context, tx *sql.Tx, actor Actor) (Member, error) {
	if err := r.authorizeRoomAdmin(ctx, tx, actor, true); err != nil {
		return Member{}, err
	}
	if actor.MemberID == "" {
		return Member{}, fmt.Errorf("%w: setting a status needs a session attached to the human", ErrForbidden)
	}
	member, err := getMemberTx(ctx, tx, actor.MemberID, "")
	if err != nil {
		return Member{}, err
	}
	if member.Kind != MemberHuman || member.HumanStatus == nil {
		return Member{}, ErrForbidden
	}
	return member, nil
}
