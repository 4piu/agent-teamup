package turnlog

import "strings"

// The mappings below are the contract's table of native terminal values onto
// dispositions. A value the evidence never showed is Unmapped and keeps its
// raw native text, so nothing is guessed.

// FromCodex maps a Codex turn status and its error info (empty when none).
func FromCodex(status, errorInfo string) (Disposition, string) {
	native := status
	if errorInfo != "" {
		native += "/" + errorInfo
	}
	switch status {
	case "completed":
		return Completed, native
	case "failed":
		return Failed, native
	case "interrupted":
		return Cancelled, native
	}
	return Unmapped, native
}

// FromClaude maps a Claude result: its subtype, terminal reason, error flag
// and the command lifecycle state the stream reported for the command.
func FromClaude(subtype, terminalReason string, isError bool, lifecycle string) (Disposition, string) {
	native := subtype
	if terminalReason != "" {
		native += "/" + terminalReason
	}
	if lifecycle != "" {
		native += "/" + lifecycle
	}
	switch {
	case terminalReason == "aborted_tools" || terminalReason == "aborted_streaming":
		if subtype == "error_during_execution" {
			return Cancelled, native
		}
	case isError:
		return Failed, native
	case subtype == "success" && lifecycle == "completed":
		return Completed, native
	}
	return Unmapped, native
}

// FromACP maps an ACP stop reason. teamupCancelled and deadlineCancelled say
// that the manager itself asked for the cancel (Copilot answers a cancel with
// end_turn, so only the manager's own record can tell).
func FromACP(stopReason string, teamupCancelled, deadlineCancelled bool) (Disposition, string) {
	switch stopReason {
	case "end_turn":
		switch {
		case deadlineCancelled:
			return TimedOut, stopReason
		case teamupCancelled:
			return Cancelled, stopReason
		}
		return Completed, stopReason
	case "cancelled":
		return Cancelled, stopReason
	}
	return Unmapped, stopReason
}

// FromOpenCode maps an OpenCode idle outcome.
func FromOpenCode(outcome string) (Disposition, string) {
	switch outcome {
	case "succeeded":
		return Completed, outcome
	case "failed":
		return Failed, outcome
	case "interrupted":
		return Cancelled, outcome
	}
	return Unmapped, outcome
}

// Control event kinds.
const (
	ControlStopTask       = "stop_task"
	ControlPause          = "pause"
	ControlInterrupt      = "interrupt"
	ControlModelChange    = "model_change"
	ControlCancel         = "cancel"
	ControlDeadlineCancel = "deadline_cancel"
)

// HasControl reports whether any event is of the kind.
func HasControl(events []ControlEvent, kind string) bool {
	for _, event := range events {
		if strings.EqualFold(event.Kind, kind) {
			return true
		}
	}
	return false
}

// AdjustForControls applies the manager's own cancel records to a native end.
// Copilot only ever answers end_turn, including after a cancel, so a
// completed end after a Teamup cancel is cancelled, and after the manager's
// deadline cancel it is timed out. Every other value is unchanged.
func AdjustForControls(terminal Terminal, events []ControlEvent) Terminal {
	if terminal.Disposition != Completed || terminal.NativeTerminal != "end_turn" {
		return terminal
	}
	switch {
	case HasControl(events, ControlDeadlineCancel):
		terminal.Disposition = TimedOut
	case HasControl(events, ControlCancel):
		terminal.Disposition = Cancelled
	}
	return terminal
}
