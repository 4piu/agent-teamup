// Package worker owns the host's worker state machine and native adapters.
package worker

import "fmt"

// admitCommand keeps R-21's state decision ahead of R-22's adapter decision.
// The actor invokes this when the command reaches the head of its queue. It
// neither starts native work nor changes state; those steps remain actor-owned.
func admitCommand(state, subState, reason, kind string, capabilityRefusal func(string) string) (string, error) {
	text, err := commandRefusal(state, subState, reason, kind)
	if err != nil || text != "" {
		return text, err
	}
	return capabilityRefusal(kind), nil
}

// commandRefusal is R-21's state decision, before adapter capabilities. It is
// side-effect free so the actor can check it when a queued command reaches the
// head of its channel, against the state at that time. Empty text means allowed.
// Errors here identify invalid internal inputs, not a native refusal.
func commandRefusal(state, subState, reason, kind string) (string, error) {
	switch kind {
	case "start", "stop", "clear", "compact", "change_model", "change_autocompact", "stop_task", "remove":
	default:
		return "", fmt.Errorf("command %q has no worker state decision", kind)
	}
	switch state {
	case "starting", "recovering", "limited", "stopped", "removed":
		if subState != "" {
			return "", fmt.Errorf("sub-state on %s worker", state)
		}
	case "running":
		if subState != "idle" && subState != "busy" {
			return "", fmt.Errorf("invalid running sub-state %q", subState)
		}
	case "needs_you":
		if subState != "" {
			return "", fmt.Errorf("sub-state on needs_you worker")
		}
		switch reason {
		case "conversation_unavailable", "auth_required", "quota_exhausted", "setup_required", "model_unavailable", "model_refused", "app_changed", "folder_missing":
		default:
			return "", fmt.Errorf("unclassified needs_you reason %q", reason)
		}
	default:
		return "", fmt.Errorf("invalid worker state %q", state)
	}
	if state == "removed" {
		return "The worker was removed.", nil
	}
	if kind == "remove" || kind == "change_autocompact" {
		return "", nil
	}
	switch kind {
	case "start":
		switch state {
		case "starting":
			return "The worker is already starting.", nil
		case "running":
			return "The worker is already running.", nil
		case "recovering":
			return "The worker is reconnecting. Wait, or stop it first.", nil
		}
		return "", nil
	case "stop":
		if state == "stopped" {
			return "The worker is already stopped.", nil
		}
		return "", nil
	case "stop_task":
		if state == "running" && subState == "busy" {
			return "", nil
		}
		return "The worker has no task running.", nil
	}
	if state == "needs_you" && reason == "conversation_unavailable" && kind == "clear" {
		return "", nil
	}
	switch state {
	case "starting":
		return "The worker is starting. Try again when it's running.", nil
	case "recovering":
		return "The worker is reconnecting. Try again when it's running.", nil
	case "limited":
		if kind == "change_model" {
			return "", nil
		}
		return "The worker is waiting for its usage limit to reset. Press Try now, or stop it first.", nil
	case "stopped", "needs_you":
		if kind == "change_model" {
			return "", nil
		}
		return "The worker isn't running. Start it first.", nil
	}
	if subState == "busy" {
		switch kind {
		case "clear":
			return "The worker is busy. Clear it when it's idle.", nil
		case "compact":
			return "The worker is busy. Compact when it's idle.", nil
		}
	}
	return "", nil
}
