package connectorchat

import "time"

// Reason is an observed condition, not proof of message acknowledgment.
type Reason struct {
	Code    string     `json:"code"`
	Summary string     `json:"summary"`
	RetryAt *time.Time `json:"retry_at"`
}

// NativeSupport describes available native wake routes. It says nothing
// about mailbox reading or task completion.
type NativeSupport struct {
	Start     bool `json:"start"`
	Queue     bool `json:"queue"`
	Steer     bool `json:"steer"`
	Interrupt bool `json:"interrupt"`
}
