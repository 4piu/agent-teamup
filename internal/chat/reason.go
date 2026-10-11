package chat

import (
	"database/sql"
	"time"
)

// Reason explains a member or agent status in a stable, displayable form.
type Reason struct {
	Code    string     `json:"code"`
	Summary string     `json:"summary"`
	RetryAt *time.Time `json:"retry_at"`
}

// NativeSupport is what an agent's connector reports its native route can
// do. It is status only; delivery no longer consults it (P2 mailbox P-10
// replaces it with a wake mode in M2/M3).
type NativeSupport struct {
	Start     bool `json:"start"`
	Queue     bool `json:"queue"`
	Steer     bool `json:"steer"`
	Interrupt bool `json:"interrupt"`
}

func requireOneRow(result sql.Result) error {
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrConflict
	}
	return nil
}

func reason(code, summary string) *Reason { return &Reason{Code: code, Summary: summary} }
