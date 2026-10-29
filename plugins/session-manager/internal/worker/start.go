package worker

import (
	"fmt"
	"strconv"
	"time"
)

const appStartTimeout = 15 * time.Second

// joinedCurrentLaunch is the host actor's join evidence, not MCP presence.
// Endpoint authentication stays in the managed link; a link alone is not the
// room-join success required by system/host.md §2.
func joinedCurrentLaunch(currentNonce, incomingNonce string, roomJoined bool) bool {
	return currentNonce != "" && incomingNonce == currentNonce && roomJoined
}

func joinExpired(now, deadline time.Time) bool { return !now.Before(deadline) }

func joinFailureText(timeout time.Duration) string {
	seconds := strconv.FormatFloat(timeout.Seconds(), 'f', -1, 64)
	return fmt.Sprintf("The app started but didn't connect to the room within %s s.", seconds)
}

type joinFailureAction struct {
	undo    bool
	recover bool
	outcome string
}

// failedJoin is system/host.md §§2–3's decision for a timeout or exit before
// joining. The future actor performs Stop first, then the indicated undo or
// recovery; this pure decision does not itself perform native/store effects.
func failedJoin(kind string, committed bool) (joinFailureAction, error) {
	switch kind {
	case "create", "add_existing":
		if committed {
			return joinFailureAction{}, fmt.Errorf("%s committed before join", kind)
		}
		return joinFailureAction{undo: true, outcome: "failed"}, nil
	case "clear":
		if !committed {
			return joinFailureAction{undo: true, outcome: "failed"}, nil
		}
		return joinFailureAction{recover: true, outcome: "done"}, nil
	case "start":
		return joinFailureAction{recover: true, outcome: "done"}, nil
	case "recovery":
		return joinFailureAction{recover: true}, nil
	default:
		return joinFailureAction{}, fmt.Errorf("join failure outside a start: %q", kind)
	}
}
