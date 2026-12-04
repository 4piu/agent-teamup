package worker

import (
	"fmt"
	"strings"
	"time"
)

// missingFolderError carries the stored path, which LG-1 logs verbatim.
type missingFolderError string

func (err missingFolderError) Error() string { return string(err) }

func (a *Actor) markFolderMissing(w *WorkerRecord, err missingFolderError) {
	reason := fmt.Sprintf("The folder %s no longer exists. Put it back, then press Start, or remove this agent.", err)
	w.State, w.Reason = "needs_you", &reason
	w.SubState, w.LaunchNonce, w.RecoveringSinceUS = nil, nil, nil
	a.joinAlarm.clear()
	a.joined = false
}

// nextRecoveryDelay implements R-25 without an attempt counter or retry limit.
// The actor owns the previous delay and resets it to zero for a new cycle.
// Scheduling and durable recovery state stay in that actor, not in a second
// recovery loop or mutable policy object.
func nextRecoveryDelay(previous time.Duration) time.Duration {
	if previous == 0 {
		return time.Second
	}
	if previous >= 15*time.Second {
		return 30 * time.Second
	}
	return 2 * previous
}

// recoveryWarning evaluates the current threshold on every warning check. The
// actor supplies recovering_since and its current clock; no warning is retained
// across states or recovery cycles here. R-25's boundary is strictly greater.
func recoveryWarning(state, app string, since, now time.Time, threshold time.Duration) string {
	if state != "recovering" || now.Sub(since) <= threshold {
		return ""
	}
	return fmt.Sprintf("Can't reach %s. Still trying.", app)
}

// needsYouText is R-23's complete text table, not an error classifier. In
// particular an unclassified failure has no needs-you text: R-24 keeps it in
// recovery. Adapters still need native evidence before returning any class.
func needsYouText(class failureClass, app, detail string) (string, error) {
	switch class {
	case conversationUnavailable:
		return "The conversation can't be opened. Clear it to start a new one, or remove the worker.", nil
	case authRequired:
		return fmt.Sprintf("Sign in to %s on this machine, then press Start.", app), nil
	case quotaExhausted:
		return fmt.Sprintf("%s quota is used up. Start again after it resets.", app), nil
	case setupRequired:
		if detail == "" {
			return fmt.Sprintf("%s needs setup on this machine. The details are in the host's log. Then press Start.", app), nil
		}
		return fmt.Sprintf("%s needs setup on this machine: %s. Then press Start.", app, detail), nil
	default:
		return "", fmt.Errorf("unclassified needs_you reason %q", class)
	}
}

// modelRefusedText is the needs-you reason for a model the app refused: the
// app's own message, trimmed, at most 500 characters, ended with a full stop
// when it has no end mark.
func modelRefusedText(app, model, message string) string {
	message = strings.TrimSpace(message)
	if r := []rune(message); len(r) > 500 {
		message = string(r[:499]) + "…"
	}
	if message != "" && !strings.ContainsAny(message[len(message)-1:], ".!?") {
		message += "."
	}
	if message == "" {
		message = "No reason was given."
	}
	return fmt.Sprintf("%s refused the model %s: %s Change the model, then press Start.", app, model, message)
}
