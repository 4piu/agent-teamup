package webui

import (
	"fmt"
	"io"
	"os"
	"strconv"
)

// connectorProtocol is the protocol this launcher speaks to the room.
const connectorProtocol = 1

// minRoomProtocol is the lowest room protocol this launcher accepts. Test builds
// raise it with -ldflags '-X github.com/4piu/agent-teamup/plugins/webui.minRoomProtocol=2'.
// It is parsed once; an invalid value stops the launcher at start.
var minRoomProtocol = "1"

var minRoomProtocolValue = parseMinRoomProtocol(minRoomProtocol)

func parseMinRoomProtocol(value string) int {
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < 1 {
		panic(fmt.Sprintf("webui: minRoomProtocol must be a whole number of at least 1, not %q", value))
	}
	return parsed
}

// roomProtocolOrOne reads a bootstrap response's connector_protocol. Protocol 1
// was defined before the field existed, so a missing field means protocol 1.
func roomProtocolOrOne(field *int) int {
	if field == nil {
		return 1
	}
	return *field
}

// errRoomTooOld is the launcher's local refusal of a room below its minimum.
// The user line carries no numbers; the numbers go to the launcher log and to
// the page console through the proxy answer's details.
type errRoomTooOld struct {
	Room    int
	Minimum int
}

const roomTooOldMessage = "This app needs a newer Teamup room. Update Teamup in this project to continue."

func (*errRoomTooOld) Error() string { return roomTooOldMessage }

func (e *errRoomTooOld) diagnostic() string {
	return fmt.Sprintf("room protocol %d, this app needs room protocol %d or newer", e.Room, e.Minimum)
}

// checkRoomProtocol refuses a room whose protocol is below the launcher's minimum.
func checkRoomProtocol(room int) error {
	if room < minRoomProtocolValue {
		return &errRoomTooOld{Room: room, Minimum: minRoomProtocolValue}
	}
	return nil
}

// launcherLog receives the launcher's diagnostics (the plugin's stderr is its log).
var launcherLog io.Writer = os.Stderr
