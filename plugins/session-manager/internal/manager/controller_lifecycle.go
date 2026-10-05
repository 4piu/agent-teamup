package manager

import "context"

// nativeControllerLifecycle is the shutdown surface shared by native harness
// controllers, not connector bridges or proxies. These methods alone do not
// prove task cancellation, process exit or ownership handback; the existing
// captured-exit checks establish that evidence separately.
type nativeControllerLifecycle interface {
	Close(context.Context) error
	Done() <-chan struct{}
}
