package copilot

import (
	"errors"
	"net/http"
	"testing"
)

func TestReconnectableRoomErrorClassification(t *testing.T) {
	for name, test := range map[string]struct {
		err  error
		want bool
	}{
		"transport":          {err: errors.New("broken pipe"), want: true},
		"unauthorized":       {err: &roomAPIError{status: http.StatusUnauthorized}, want: true},
		"server unavailable": {err: &roomAPIError{status: http.StatusServiceUnavailable}, want: true},
		"bad request":        {err: &roomAPIError{status: http.StatusBadRequest}, want: false},
		"oversized response": {err: errRoomResponseTooLarge, want: false},
		"invalid response":   {err: errors.Join(errors.New("decode response"), errRoomResponseInvalid), want: false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := reconnectableRoomError(test.err); got != test.want {
				t.Fatalf("reconnectableRoomError(%v) = %t, want %t", test.err, got, test.want)
			}
		})
	}
}

func TestRoomTransportErrorDoesNotExposePrivateCause(t *testing.T) {
	cause := errors.New("dial unix /private/project/socket: refused")
	failure := &roomTransportError{cause: cause}
	if failure.Error() != "Teamup API transport failed" {
		t.Fatalf("transport error = %q", failure.Error())
	}
	if !errors.Is(failure, cause) {
		t.Fatal("transport error did not retain its internal cause")
	}
}

func TestInstructionUpdatesCoalesceToChangedMarker(t *testing.T) {
	room := &copilotRoom{attachment: attachment{Instructions: []instruction{{ChannelID: "channel-1", Text: "old", Revision: 1}}}}
	for revision := int64(2); revision < 10_000; revision++ {
		room.recordInstructionChangesLocked([]instruction{{ChannelID: "channel-1", Text: "replacement", Revision: revision}})
		room.attachment.Instructions = []instruction{{ChannelID: "channel-1", Text: "replacement", Revision: revision}}
	}
	if !room.takeInstructionUpdate() {
		t.Fatal("instruction revisions did not set the changed marker")
	}
	if room.takeInstructionUpdate() {
		t.Fatal("instruction changed marker was not consumed")
	}
	room.recordInstructionChangesLocked(nil)
	if !room.takeInstructionUpdate() {
		t.Fatal("cohort removal did not set the changed marker")
	}
}
