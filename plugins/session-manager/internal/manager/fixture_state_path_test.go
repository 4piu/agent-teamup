package manager

import (
	"context"
	"sync"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// fixtureStatePaths remembers where each fixture database was opened. The
// production configuration no longer carries a state path, but a few tests
// reach into the database file directly.
var fixtureStatePaths sync.Map

func openFixtureStore(ctx context.Context, path, projectID string) (*store.Store, error) {
	state, err := store.Open(ctx, path, projectID)
	if err == nil {
		fixtureStatePaths.Store(state, path)
	}
	return state, err
}

func fixtureStatePath(m *NativeManager) string {
	path, _ := fixtureStatePaths.Load(m.store)
	value, _ := path.(string)
	return value
}
