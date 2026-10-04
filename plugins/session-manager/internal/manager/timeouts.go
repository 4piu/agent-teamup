package manager

import (
	"context"
	"time"
)

const (
	controllerStartupTimeout = 15 * time.Second
	proxyHandshakeTimeout    = 15 * time.Second
	onboardingTimeout        = 2 * time.Minute
	releaseStepTimeout       = 10 * time.Second
	configurationStepTimeout = 15 * time.Second
	persistenceTimeout       = 5 * time.Second
)

// boundedContext bounds a protocol setup, observation or cleanup step. It is
// not an ACP task-duration limit. An earlier caller deadline is preserved.
func boundedContext(parent context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, limit)
}

func persistenceContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), persistenceTimeout)
}
