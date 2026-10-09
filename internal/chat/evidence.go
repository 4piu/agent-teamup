package chat

import (
	"context"
	"fmt"

	"github.com/4piu/agent-teamup/internal/evidence"
)

// AuthenticateReportGrant resolves a presented report grant for the evidence
// route only. A grant never authenticates any other route.
func (r *Repository) AuthenticateReportGrant(ctx context.Context, secret evidence.Secret) (evidence.Grant, error) {
	tx, err := r.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return evidence.Grant{}, fmt.Errorf("begin report grant read: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck -- read-only transaction.
	return evidence.Authenticate(ctx, tx, secret)
}
