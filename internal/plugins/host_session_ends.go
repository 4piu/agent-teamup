package plugins

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/storage"
)

type hostSessionEnd struct{ hostID, sessionID string }
type hostSessionEndsKey struct{}
type hostSessionEnds struct {
	repository *ProjectRepository
	facts      []hostSessionEnd
}

// collectHostSessionEnds belongs to one synchronous outer operation. Nested
// repository calls carry its local facts through context; only the outer defer
// delivers them, after every owning lock/transition has been released. It is
// neither a queue nor a retry mechanism, and is never shared with goroutines.
func (repository *ProjectRepository) collectHostSessionEnds(ctx context.Context) (context.Context, func()) {
	if collection, ok := ctx.Value(hostSessionEndsKey{}).(*hostSessionEnds); ok && collection.repository == repository {
		return ctx, func() {}
	}
	collection := &hostSessionEnds{repository: repository}
	return context.WithValue(ctx, hostSessionEndsKey{}, collection), func() {
		if repository.onHostSessionEnded == nil {
			return
		}
		for _, fact := range collection.facts {
			repository.onHostSessionEnded(fact.hostID, fact.sessionID)
		}
	}
}

// recordHostSessionEnd is called only after the terminal transaction commits,
// while the operation still owns repository.mu (or in constructor isolation).
func (repository *ProjectRepository) recordHostSessionEnd(ctx context.Context, hostID, sessionID string) {
	if sessionID == "" {
		return
	}
	collection, ok := ctx.Value(hostSessionEndsKey{}).(*hostSessionEnds)
	if !ok || collection.repository != repository {
		panic("session end has no owning operation")
	}
	fact := hostSessionEnd{hostID: hostID, sessionID: sessionID}
	for _, prior := range collection.facts {
		if prior == fact {
			return
		}
	}
	collection.facts = append(collection.facts, fact)
}

func (repository *ProjectRepository) appendHostUpdatedTx(ctx context.Context, tx *sql.Tx, hostID string) error {
	seq, err := storage.AllocateProjectSequence(ctx, tx)
	if err != nil {
		return err
	}
	id, err := identity.GenerateFrom("evt", repository.entropy)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO durable_events(sequence,event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,operation,payload_json)
VALUES(?,?,'host.updated',1,?,'system','host',?,'host.updated','{}')`, seq, id, repository.now().UnixMicro(), hostID)
	if err != nil {
		return fmt.Errorf("append host open hint: %w", err)
	}
	return nil
}
