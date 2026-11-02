//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"testing"
)

// Only membership notifications may interleave a synchronous fixture request.
// Collect them rather than treating an arbitrary out-of-band frame as a reply.
func blackBoxBridgeFrameIsResponse(frame copilotBridgeFrame, id string) (bool, error) {
	return blackBoxBridgeFrameIsResponseVersion(frame, id, 2)
}

func blackBoxBridgeFrameIsResponseVersion(frame copilotBridgeFrame, id string, version int) (bool, error) {
	if frame.Version != version {
		return false, fmt.Errorf("unexpected bridge version: %+v", frame)
	}
	if frame.Kind == "event" && frame.Method == "bridge.membership" && frame.ID == "" && frame.Error == nil {
		if err := checkBlackBoxMembership(frame.Payload, true); err != nil {
			return false, err
		}
		return false, nil
	}
	if frame.Kind != "response" || frame.ID != id {
		return false, fmt.Errorf("response = %+v, want id %s", frame, id)
	}
	return true, nil
}

func checkBlackBoxMembership(payload json.RawMessage, requireFreshJoin bool) error {
	var membership struct {
		Generation int   `json:"child_generation"`
		FreshJoin  *bool `json:"fresh_join"`
		Pin        *struct {
			MemberID string `json:"member_id"`
		} `json:"pinned_member"`
	}
	if err := json.Unmarshal(payload, &membership); err != nil {
		return err
	}
	// All the process fixtures in these readers use child generation 1.
	// Shared hold omits fresh_join when false; the two bridge protocols require it.
	if membership.Generation != 1 || (requireFreshJoin && membership.FreshJoin == nil) || membership.Pin == nil || membership.Pin.MemberID == "" {
		return fmt.Errorf("invalid fixture membership: %s", payload)
	}
	return nil
}

func readBlackBoxBridgeResponse(t *testing.T, read func() copilotBridgeFrame, id string, memberships *[]json.RawMessage) copilotBridgeFrame {
	t.Helper()
	return readBlackBoxBridgeResponseVersion(t, read, id, memberships, 2)
}

func readBlackBoxBridgeResponseVersion(t *testing.T, read func() copilotBridgeFrame, id string, memberships *[]json.RawMessage, version int) copilotBridgeFrame {
	t.Helper()
	for n := 0; n < 64; n++ {
		frame := read()
		response, err := blackBoxBridgeFrameIsResponseVersion(frame, id, version)
		if err != nil {
			t.Fatal(err)
		}
		if response {
			return frame
		}
		*memberships = append(*memberships, frame.Payload)
	}
	t.Fatal("too many membership events without a response")
	return copilotBridgeFrame{}
}

func TestBlackBoxBridgeReaderCollectsMembershipAndMatchesResponse(t *testing.T) {
	membership := copilotBridgeFrame{Version: 2, Kind: "event", Method: "bridge.membership", Payload: json.RawMessage(`{"child_generation":1,"fresh_join":true,"pinned_member":{"member_id":"mem_fixture"}}`)}
	frames := []copilotBridgeFrame{membership, {Version: 2, Kind: "response", ID: "join"}, membership, {Version: 2, Kind: "response", ID: "status"}}
	read := func() copilotBridgeFrame { frame := frames[0]; frames = frames[1:]; return frame }
	var collected []json.RawMessage
	for _, id := range []string{"join", "status"} {
		if frame := readBlackBoxBridgeResponse(t, read, id, &collected); frame.ID != id {
			t.Fatalf("response: %+v", frame)
		}
	}
	if len(collected) != 2 || len(frames) != 0 {
		t.Fatalf("collected %d events; remaining frames %d", len(collected), len(frames))
	}
	for _, frame := range []copilotBridgeFrame{
		{Version: 2, Kind: "response", ID: "wrong"},
		{Version: 2, Kind: "event", Method: "unexpected"},
		{Version: 2, Kind: "event", Method: "bridge.membership", Payload: json.RawMessage(`{}`)},
		{Version: 2, Kind: "event", Method: "bridge.membership", Payload: json.RawMessage(`{"child_generation":1,"pinned_member":{"member_id":"mem_fixture"}}`)},
		{Version: 1, Kind: "response", ID: "join"},
	} {
		if _, err := blackBoxBridgeFrameIsResponse(frame, "join"); err == nil {
			t.Fatalf("accepted unexpected frame: %+v", frame)
		}
	}
	if err := checkBlackBoxMembership(json.RawMessage(`{"child_generation":1,"pinned_member":{"member_id":"mem_fixture"}}`), false); err != nil {
		t.Fatalf("hold may omit false fresh_join: %v", err)
	}
}
