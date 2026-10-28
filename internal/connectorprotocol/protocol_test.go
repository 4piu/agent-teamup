package connectorprotocol

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestBuildProtocolOverride(t *testing.T) {
	original := BuildProtocol
	t.Cleanup(func() { BuildProtocol = original })
	BuildProtocol = "2"
	if got := Current(); got != 2 {
		t.Fatalf("Current() = %d, want 2", got)
	}
	BuildProtocol = "invalid"
	if got := Current(); got != 0 {
		t.Fatalf("invalid Current() = %d, want 0", got)
	}
}

func TestCheckRefusesOnlyBelowTheMinimum(t *testing.T) {
	original, originalMinimum := roomMinimum, BuildProtocol
	t.Cleanup(func() { roomMinimum, BuildProtocol = original, originalMinimum })
	for _, test := range []struct {
		minimum, client int
		refused         bool
	}{{1, 0, true}, {1, 1, false}, {1, 2, false}, {2, 1, true}, {2, 2, false}} {
		roomMinimum = test.minimum
		err := Check(test.client)
		if (err != nil) != test.refused {
			t.Fatalf("minimum %d, client %d: err = %v, refused = %v", test.minimum, test.client, err, test.refused)
		}
		if err != nil {
			var refused *RefusedError
			if !errors.As(err, &refused) || refused.Minimum != test.minimum || refused.Current != Current() {
				t.Fatalf("refusal = %#v, want minimum %d and current %d", err, test.minimum, Current())
			}
			if err.Error() != "Teamup was updated. Restart this app to reconnect." {
				t.Fatalf("refusal text = %q", err.Error())
			}
		}
	}
}

func TestRoomProtocolReadsAMissingFieldAsOne(t *testing.T) {
	two, zero := 2, 0
	for _, test := range []struct {
		in   *int
		want int
	}{{nil, 1}, {&zero, 0}, {&two, 2}} {
		if got := RoomProtocol(test.in); got != test.want {
			t.Fatalf("RoomProtocol = %d, want %d", got, test.want)
		}
	}
}

func TestCheckRoomRefusesARoomBelowTheClientMinimum(t *testing.T) {
	original := clientRoomMinimum
	t.Cleanup(func() { clientRoomMinimum = original })
	const sentence = "This app needs a newer Teamup room. Update Teamup in this project to continue."
	for _, test := range []struct {
		minimum, room int
		refused       bool
	}{{1, 0, true}, {1, 1, false}, {1, 2, false}, {2, 1, true}, {2, 2, false}} {
		clientRoomMinimum = test.minimum
		err := CheckRoom(test.room)
		if (err != nil) != test.refused {
			t.Fatalf("client minimum %d, room %d: err = %v", test.minimum, test.room, err)
		}
		if err == nil {
			continue
		}
		var tooOld *RoomTooOldError
		if !errors.As(err, &tooOld) || tooOld.Room != test.room || tooOld.Minimum != test.minimum {
			t.Fatalf("refusal = %#v", err)
		}
		if err.Error() != sentence || strings.ContainsAny(err.Error(), "0123456789") {
			t.Fatalf("user line = %q, want the sentence with no numbers", err.Error())
		}
		if !strings.Contains(tooOld.Diagnostic(), fmt.Sprint(test.room)) || !strings.Contains(tooOld.Diagnostic(), fmt.Sprint(test.minimum)) {
			t.Fatalf("diagnostic = %q must carry both numbers", tooOld.Diagnostic())
		}
	}
}

func TestInvalidMinimumPanicsAtInit(t *testing.T) {
	for _, value := range []string{"", "0", "-1", "x"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("parseMinimum(%q) did not panic", value)
				}
			}()
			parseMinimum("minConnectorProtocol", value)
		}()
	}
}
