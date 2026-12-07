package config

import (
	"errors"
	"time"
)

// RecoveryWarning is the live retry warning threshold. A caller reads the current
// document on each warning check; the actor must not cache a threshold at launch.
func (document Document) RecoveryWarning() (time.Duration, error) {
	if document.RecoveryWarningMs == nil {
		return time.Minute, nil
	}
	value := *document.RecoveryWarningMs
	if value < 5000 || value > 3600000 {
		return 0, errors.New("recovery_warning_ms must be between 5000 and 3600000")
	}
	return time.Duration(value) * time.Millisecond, nil
}
