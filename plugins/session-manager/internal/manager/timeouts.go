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

// boundedContext prevents one wedged harness or proxy boundary from blocking
// the single service-command consumer forever. An earlier caller deadline is
// preserved by context.WithTimeout.
func boundedContext(parent context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, limit)
}

func persistenceContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), persistenceTimeout)
}
