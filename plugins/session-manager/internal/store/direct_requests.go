package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

var idempotencyKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,128}$`)

// requestDigest binds an idempotency key to what it asked for.
func requestDigest(parts ...string) string {
	hash := sha256.New()
	for _, part := range parts {
		_, _ = hash.Write([]byte(part))
		_, _ = hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// SendDirect queues a direct message once per (author, idempotency key). The
// same key with the same request returns the message it made (replayed true,
// whatever state it is in now); the same key with a different request is a
// conflict. The key record holds a digest and the turn ID, never the text.
func (s *Store) SendDirect(ctx context.Context, request DirectRequest, key string) (DirectMessage, bool, error) {
	if !idempotencyKeyPattern.MatchString(key) {
		return DirectMessage{}, false, errors.New("an idempotency key of 1 to 128 URL-safe characters is required")
	}
	digest := requestDigest("send", request.BindingID, request.Text)
	return s.keyedDirect(ctx, request.BindingID, request.AuthorMemberID, key, digest, func(tx *sql.Tx) (DirectMessage, error) {
		return enqueueDirectTx(ctx, tx, request)
	})
}

// ResendDirectKeyed queues the kept text of an uncertain message as a new message
// (new chat and input IDs), once per (author, key), and deletes the old
// payload. The old turn stays, and the reader keeps checking its key.
func (s *Store) ResendDirectKeyed(ctx context.Context, turnID, actorMemberID string, operator bool, key string) (DirectMessage, bool, error) {
	if !idempotencyKeyPattern.MatchString(key) {
		return DirectMessage{}, false, errors.New("an idempotency key of 1 to 128 URL-safe characters is required")
	}
	old, err := s.GetDirect(ctx, turnID)
	if err != nil {
		return DirectMessage{}, false, err
	}
	author := old.Turn.AuthorMemberID
	if !operator && author != actorMemberID {
		return DirectMessage{}, false, ErrNotAuthorized
	}
	digest := requestDigest("resend", turnID)
	return s.keyedDirect(ctx, old.Turn.BindingID, author, key, digest, func(tx *sql.Tx) (DirectMessage, error) {
		kept, err := directTx(ctx, tx, turnID)
		if err != nil {
			return DirectMessage{}, err
		}
		if kept.AttemptState != turnlog.AttemptUncertain {
			return DirectMessage{}, ErrPhase
		}
		fresh, err := enqueueDirectTx(ctx, tx, DirectRequest{BindingID: old.Turn.BindingID, AuthorMemberID: author, Text: kept.Text})
		if err != nil {
			return DirectMessage{}, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM manager_direct_messages WHERE turn_id=?`, turnID); err != nil {
			return DirectMessage{}, err
		}
		return fresh, nil
	})
}

func (s *Store) keyedDirect(ctx context.Context, bindingID, author, key, digest string, create func(*sql.Tx) (DirectMessage, error)) (DirectMessage, bool, error) {
	if !validText(author, 128) {
		return DirectMessage{}, false, errors.New("a direct message needs its author")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DirectMessage{}, false, err
	}
	defer tx.Rollback()
	var storedDigest, turnID string
	err = tx.QueryRowContext(ctx, `SELECT request_digest,turn_id FROM manager_direct_requests WHERE author_member_id=? AND idempotency_key=?`, author, key).Scan(&storedDigest, &turnID)
	switch {
	case err == nil:
		if storedDigest != digest {
			return DirectMessage{}, false, ErrCommandConflict
		}
		if message, found, err := directIfPresentTx(ctx, tx, turnID); err != nil {
			return DirectMessage{}, false, err
		} else if found {
			return message, true, nil
		}
		// The record it named was pruned; the key is free again.
		if _, err := tx.ExecContext(ctx, `DELETE FROM manager_direct_requests WHERE author_member_id=? AND idempotency_key=?`, author, key); err != nil {
			return DirectMessage{}, false, err
		}
	case !errors.Is(err, sql.ErrNoRows):
		return DirectMessage{}, false, err
	}
	message, err := create(tx)
	if err != nil {
		return DirectMessage{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO manager_direct_requests(author_member_id,idempotency_key,request_digest,binding_id,turn_id,created_at) VALUES(?,?,?,?,?,?)`,
		author, key, digest, bindingID, message.Turn.TurnID, stamp(time.Now())); err != nil {
		return DirectMessage{}, false, err
	}
	return message, false, tx.Commit()
}

func directIfPresentTx(ctx context.Context, tx *sql.Tx, turnID string) (DirectMessage, bool, error) {
	message, err := directTx(ctx, tx, turnID)
	if errors.Is(err, ErrNotFound) {
		return DirectMessage{}, false, nil
	}
	return message, err == nil, err
}

// QueuedDirectBindings lists the workers with a direct message waiting to be
// submitted.
func (s *Store) QueuedDirectBindings(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT d.binding_id FROM manager_direct_messages d JOIN manager_turns t ON t.turn_id=d.turn_id
WHERE d.attempt_state='queued' AND t.state='pending' ORDER BY d.binding_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// DirectAttemptInFlight reports whether a worker has a message committed to
// `attempting` and not yet resolved.
func (s *Store) DirectAttemptInFlight(ctx context.Context, bindingID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM manager_direct_messages WHERE binding_id=? AND attempt_state='attempting'`, bindingID).Scan(&n)
	return n > 0, err
}

// HasUncertainDirect reports whether any direct message has a kept payload in
// the uncertain state.
func (s *Store) HasUncertainDirect(ctx context.Context) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM manager_direct_messages WHERE attempt_state='uncertain'`).Scan(&n)
	return n > 0, err
}
