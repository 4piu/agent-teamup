package config

import (
	"errors"
	"time"
)

func (d Document) LimitRetryInterval() (time.Duration, error) {
	if d.LimitRetryIntervalMs == nil {
		return 30 * time.Minute, nil
	}
	v := *d.LimitRetryIntervalMs
	if v < 60000 || v > 86400000 {
		return 0, errors.New("limit_retry_interval_ms must be between 60000 and 86400000")
	}
	return time.Duration(v) * time.Millisecond, nil
}
