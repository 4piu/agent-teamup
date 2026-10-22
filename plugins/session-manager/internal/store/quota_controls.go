package store

import (
	"context"
	"errors"
	"time"
)

// ClearConversation commits the replacement boundary only after the old
// controller has been proved absent. The ownership and turn records retain
// the previous native identity for history; it is never an acquire target.
func (s *Store) ClearConversation(ctx context.Context, commandID string, restart bool) (Binding, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, err
	}
	defer tx.Rollback()
	if err = requireUncutTx(ctx, tx, commandID); err != nil {
		return Binding{}, err
	}
	j, found, err := getJournalTx(ctx, tx, commandID)
	if err != nil {
		return Binding{}, err
	}
	if !found || j.Operation != "worker.clear" || j.Terminal != "" {
		return Binding{}, ErrPhase
	}
	b, err := getBindingTx(ctx, tx, j.BindingID)
	if err != nil {
		return Binding{}, err
	}
	if b.ActiveCommandID != commandID || removalFenced(b) {
		return Binding{}, ErrReserved
	}
	if (b.ControlOwner != nil && b.ControlOwner.ControlMode != "byoc") || b.PendingOwnerRelease != nil || b.PendingControlClaim != nil {
		return Binding{}, errors.New("old controller ownership has not been released")
	}
	controller := "none"
	if restart {
		controller = "starting"
	}
	if b.NativeLocator != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO cleared_conversations(binding_id,native_locator) VALUES(?,?)`, b.ID, b.NativeLocator); err != nil {
			return Binding{}, err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE bindings SET native_locator=NULL,controller_state=?,turn_state='idle',attachment_state='unknown',desired_running=0,recovery_attempt_consumed=0,revision=revision+1,updated_at=? WHERE id=? AND active_command_id=?`, controller, time.Now().UTC().Format(time.RFC3339Nano), b.ID, commandID)
	if err != nil {
		return Binding{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE journals SET phase='reserved' WHERE command_id=?`, commandID)
	if err != nil {
		return Binding{}, err
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, err
	}
	return s.Get(ctx, b.ID)
}

// ConversationSessions lists cleared native identities, newest first. These
// survive turn-log retention; ordinary acquire uses only bindings.
func (s *Store) ConversationSessions(ctx context.Context, bindingID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT native_locator FROM cleared_conversations WHERE binding_id=? ORDER BY seq DESC`, bindingID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sessions []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		sessions = append(sessions, id)
	}
	return sessions, rows.Err()
}
