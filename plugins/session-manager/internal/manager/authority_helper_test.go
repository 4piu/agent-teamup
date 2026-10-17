package manager

import (
	"context"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// authorizedContext is a dispatch context for a command the core issued an
// effect epoch to; creating commands are refused without one.
func authorizedContext() context.Context { return store.WithCoreAuthority(context.Background(), 1) }
