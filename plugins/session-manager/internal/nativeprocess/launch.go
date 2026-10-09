package nativeprocess

import "errors"

// LaunchFailure carries evidence from the process-start boundary. A missing
// controller or a timeout alone is never evidence that no process started.
type LaunchFailure struct {
	cause    error
	started  bool
	identity Identity
}

func (e *LaunchFailure) Error() string { return e.cause.Error() }
func (e *LaunchFailure) Unwrap() error { return e.cause }

// WrapLaunchError is called by launch implementations only, with started set
// immediately after exec.Start succeeds and identity captured before cleanup.
func WrapLaunchError(err error, started bool, identity Identity) error {
	if err == nil {
		return nil
	}
	return &LaunchFailure{cause: err, started: started, identity: identity}
}

func NeverStarted(err error) bool {
	var evidence *LaunchFailure
	return errors.As(err, &evidence) && !evidence.started
}

func FailedLaunchIdentity(err error) (Identity, bool) {
	var evidence *LaunchFailure
	if !errors.As(err, &evidence) || !evidence.started || !evidence.identity.Valid() {
		return Identity{}, false
	}
	return evidence.identity, true
}
