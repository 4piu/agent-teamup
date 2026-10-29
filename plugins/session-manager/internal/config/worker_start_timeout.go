package config

import (
	"errors"
	"time"
)

// WorkerStartTimeout is system/host.md §2's join setting. The actor reads the
// current document once per start; reloads affect the next start, not a wait
// already in progress. This is distinct from the adapter's fixed 15s bound.
func (document Document) WorkerStartTimeout() (time.Duration, error) {
	if document.WorkerStartTimeoutMs == nil {
		return 120 * time.Second, nil
	}
	value := *document.WorkerStartTimeoutMs
	if value < 10000 || value > 900000 {
		return 0, errors.New("worker_start_timeout_ms must be between 10000 and 900000")
	}
	return time.Duration(value) * time.Millisecond, nil
}
