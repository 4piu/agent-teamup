// Package connectorprotocol defines the room bootstrap protocol shared by
// shipping connectors, operator clients, and managed workers.
package connectorprotocol

import (
	"fmt"
	"strconv"
)

// RemovedAgentMessage is the text of the 403 "forbidden" answer to a bootstrap
// for an agent whose member was removed from the room. A connector reads the
// answer as that member's removal, which that status and code alone do not say.
const RemovedAgentMessage = "This agent was removed from the room."

// BuildProtocol is a string so acceptance can build a deliberately newer
// connector with -ldflags '-X .../internal/connectorprotocol.BuildProtocol=2'.
// Shipping builds leave it at 1.
var BuildProtocol = "1"

// minConnectorProtocol is the lowest client protocol this room accepts. Test
// builds raise it with -ldflags '-X .../internal/connectorprotocol.minConnectorProtocol=2'.
var minConnectorProtocol = "1"

// minRoomProtocol is the lowest room protocol this client accepts. Test builds
// raise it with -ldflags '-X .../internal/connectorprotocol.minRoomProtocol=2'.
var minRoomProtocol = "1"

// Both minimums are parsed once, at start. An invalid build value is a build
// mistake and stops the process instead of silently accepting every peer.
var (
	roomMinimum       = parseMinimum("minConnectorProtocol", minConnectorProtocol)
	clientRoomMinimum = parseMinimum("minRoomProtocol", minRoomProtocol)
)

func parseMinimum(name, value string) int {
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < 1 {
		panic(fmt.Sprintf("connectorprotocol: %s must be a whole number of at least 1, not %q", name, value))
	}
	return parsed
}

func Current() int {
	value, err := strconv.Atoi(BuildProtocol)
	if err != nil || value < 1 {
		return 0
	}
	return value
}

// Minimum is the lowest client protocol this room accepts.
func Minimum() int { return roomMinimum }

// RefusedError is the room's refusal of a client below its minimum. Its text is
// the one every client has always shown; the two protocol numbers travel only
// in the response details.
type RefusedError struct {
	Minimum int
	Current int
}

func (*RefusedError) Error() string { return "Teamup was updated. Restart this app to reconnect." }

// Check refuses a client whose protocol is below the room's minimum.
func Check(client int) error {
	if client < roomMinimum {
		return &RefusedError{Minimum: roomMinimum, Current: Current()}
	}
	return nil
}

// RoomProtocol reads a response's connector_protocol. Protocol 1 was defined
// before the field existed, so a missing field means protocol 1.
func RoomProtocol(field *int) int {
	if field == nil {
		return 1
	}
	return *field
}

// RoomTooOldError is a client's local refusal of a room below the client's own
// minimum. The user line carries no numbers; Diagnostic carries them for logs,
// CLI stderr and the browser console.
type RoomTooOldError struct {
	Room    int
	Minimum int
}

func (*RoomTooOldError) Error() string {
	return "This app needs a newer Teamup room. Update Teamup in this project to continue."
}

// Is lets errors.Is match any room-too-old refusal against a *RoomTooOldError
// target, whatever its numbers.
func (*RoomTooOldError) Is(target error) bool {
	_, ok := target.(*RoomTooOldError)
	return ok
}

// Diagnostic names the numbers behind the refusal.
func (e *RoomTooOldError) Diagnostic() string {
	return fmt.Sprintf("room protocol %d, this app needs room protocol %d or newer", e.Room, e.Minimum)
}

// CheckRoom refuses a room whose protocol is below this client's own minimum.
func CheckRoom(room int) error {
	if room < clientRoomMinimum {
		return &RoomTooOldError{Room: room, Minimum: clientRoomMinimum}
	}
	return nil
}
