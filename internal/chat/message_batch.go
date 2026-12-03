package chat

import (
	"context"
	"database/sql"
	"errors"

	"github.com/4piu/agent-teamup/internal/identity"
)

// BatchGetMessagesFor reads the requested IDs against one snapshot and
// partitions them in request order using the single-message visibility rule.
func (r *Repository) BatchGetMessagesFor(ctx context.Context, viewer EventViewer, ids []string) ([]Message, []string, error) {
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()

	messages := make([]Message, 0, len(ids))
	missing := make([]string, 0)
	for _, id := range ids {
		if err := identity.Validate(id, "msg"); err != nil {
			missing = append(missing, id)
			continue
		}
		message, err := r.loadReadableMessage(ctx, tx, viewer, id)
		if errors.Is(err, ErrNotFound) {
			missing = append(missing, id)
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		messages = append(messages, message)
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return messages, missing, nil
}

func (r *Repository) loadReadableMessage(ctx context.Context, tx *sql.Tx, viewer EventViewer, id string) (Message, error) {
	if err := readableMessage(ctx, tx, viewer, id); err != nil {
		return Message{}, err
	}
	return loadMessage(ctx, tx, viewer.MemberID, id, r.messageReadAfterEnvelope)
}
