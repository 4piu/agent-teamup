package claude

import (
	"fmt"
)

type DriverError struct {
	Operation        string
	DefiniteNoEffect bool
	OutcomeUnknown   bool
	Cause            error
}

func (err *DriverError) Error() string { return fmt.Sprintf("Claude driver %s failed", err.Operation) }
func (err *DriverError) Unwrap() error { return err.Cause }
