package chat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
)

// ChannelDeleteGuard holds a bridge's own outbound admission fence across the
// core commit. Commit purges its private channel copies after core commits;
// Release drops the fence on either success or abort. A bridge must recover an
// interrupted, already-committed cleanup before resuming outbound work.
type ChannelDeleteGuard interface {
	Validate(context.Context) error
	Commit(context.Context) error
	Release()
}

// ChannelDeleteBarrier prepares the current bridge generation for deleting a
// channel. It receives the latest accepted sequence before the core fence.
type ChannelDeleteBarrier func(context.Context, string, int64) (ChannelDeleteGuard, error)

const channelDeleteWait = 2 * time.Second

// DeleteChannel removes one non-global channel and its Teamup-local history.
// Pending native work is fenced then removed; executing work must settle first.
// A non-nil barrier is required by the caller whenever a bridge can emit
// effects for this room. An error wrapping ErrChannelCleanupPending means the
// core deletion committed but the bridge's private cleanup needs recovery.
func (r *Repository) DeleteChannel(
	ctx context.Context, actor Actor, channelID string, expectedRevision int64,
	bridgeBarrier ChannelDeleteBarrier,
) error {
	if err := identity.Validate(channelID, "chn"); err != nil {
		return fmt.Errorf("%w: invalid channel ID", ErrInvalidRequest)
	}
	if expectedRevision < 1 {
		return fmt.Errorf("%w: expected revision must be positive", ErrInvalidRequest)
	}

	r.mu.Lock()
	if _, present := r.deletingChannels[channelID]; present {
		deleting, err := channelDeleting(ctx, r.store.DB(), channelID)
		r.mu.Unlock()
		if err != nil {
			return err
		}
		if deleting {
			return ErrNotFound
		}
		return ErrChannelBusy
	}
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := mutableChannel(ctx, tx, channelID); err != nil {
			return err
		}
		if err := r.authorizeRoomAdmin(ctx, tx, actor, true); err != nil {
			return err
		}
		channel, err := getChannelTx(ctx, tx, channelID)
		if err != nil {
			return err
		}
		if channel.Global {
			return ErrGlobalChannel
		}
		if channel.Revision != expectedRevision {
			return ErrStaleRevision
		}
		return nil
	})
	if err != nil {
		r.mu.Unlock()
		return err
	}
	r.deletingChannels[channelID] = struct{}{}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.deletingChannels, channelID)
		r.mu.Unlock()
	}()

	waitCtx, cancel := context.WithTimeout(ctx, channelDeleteWait)
	defer cancel()

	// The process-local fence keeps this indexed watermark stable until commit.
	lastSequence, err := r.channelDeleteSequence(ctx, channelID)
	if err != nil {
		return err
	}
	var guard ChannelDeleteGuard
	if bridgeBarrier != nil {
		guard, err = bridgeBarrier(waitCtx, channelID, lastSequence)
		if err != nil {
			return channelDeleteWaitError(ctx, err)
		}
		if guard == nil {
			return fmt.Errorf("%w: bridge returned no deletion guard", ErrChannelBusy)
		}
		defer guard.Release()
	}

	r.mu.Lock()
	if guard != nil {
		if err := guard.Validate(waitCtx); err != nil {
			r.mu.Unlock()
			return channelDeleteWaitError(ctx, err)
		}
	}
	err = r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := mutableChannel(ctx, tx, channelID); err != nil {
			return err
		}
		if err := r.authorizeRoomAdmin(ctx, tx, actor, true); err != nil {
			return err
		}
		channel, err := getChannelTx(ctx, tx, channelID)
		if err != nil {
			return err
		}
		if channel.Global {
			return ErrGlobalChannel
		}
		if channel.Revision != expectedRevision {
			return ErrStaleRevision
		}
		// The durable marker is the visibility boundary; no history is walked.
		if _, err := tx.ExecContext(ctx, "INSERT INTO channel_deletions(channel_id,started_at_us) VALUES(?,?)", channelID, r.now().UnixMicro()); err != nil {
			return err
		}
		if err := r.appendActivity(ctx, tx, actor, "channel.delete", "channel", channelID); err != nil {
			return err
		}
		return r.appendEvent(ctx, tx, actor, "channel.deleted", "channel", channelID, nil)
	})
	if err == nil {
		log.Printf("Deleting channel %s: started.", channelID)
	}
	r.mu.Unlock()
	if err != nil {
		return err
	}
	defer func() { r.mu.Lock(); r.startChannelPurgeLocked(); r.mu.Unlock() }()
	// The channel's instruction file goes once the deletion has committed.
	if err := r.instructions.Write(ChannelInstructionFile(channelID), ""); err != nil {
		return fmt.Errorf("channel deleted, but its instruction file could not be removed: %w", err)
	}
	if guard != nil {
		if err := guard.Commit(ctx); err != nil {
			return fmt.Errorf("%w: %v", ErrChannelCleanupPending, err)
		}
	}
	return nil
}

func channelDeleteWaitError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrChannelBusy) {
		return ErrChannelBusy
	}
	return err
}

// channelDeleteSequence reads at most one indexed message, independent of history.
func (r *Repository) channelDeleteSequence(ctx context.Context, channelID string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var last int64
	err := r.store.DB().QueryRowContext(ctx, `SELECT accepted_sequence FROM messages WHERE channel_id=? ORDER BY accepted_sequence DESC LIMIT 1`, channelID).Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return last, err
}
