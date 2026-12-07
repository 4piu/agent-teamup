//go:build acceptance

package followup

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// A person's stream follows channel visibility,
// Including messages between other members. Agent-viewer visibility is not asserted.
func TestPersonStreamIncludesOtherMembersChannelMessages(t *testing.T) {
	f, person := liveRoom(t)
	sender := f.liveActor("person-stream-sender")
	recipient := f.liveActor("person-stream-recipient")
	channel := f.channelID(person)

	// Prove that this attached operator's event viewer is the actual person,
	// not an unkeyed service/operator session with no acting member.
	heartbeat := f.liveJSON("POST", "/v1/session:heartbeat", person, nil)
	liveSetupCheck(t, heartbeat, 200, "")
	var session struct {
		Session struct {
			Role           string `json:"role"`
			ActingMemberID string `json:"acting_member_id"`
		} `json:"session"`
	}
	if json.Unmarshal(heartbeat.body, &session) != nil || session.Session.Role != "operator" || session.Session.ActingMemberID == "" {
		t.Fatalf("SETUP_FAILURE: attached person session identity: %s", heartbeat.body)
	}
	personID := session.Session.ActingMemberID
	isPerson := false
	for _, member := range f.members(person) {
		if member.ID == personID && member.Kind == "human" {
			isPerson = true
		}
	}
	if !isPerson || personID == sender.id || personID == recipient.id {
		t.Fatal("SETUP_FAILURE: stream viewer must be a distinct human member")
	}

	otherMembersMessage := func(phase string) string {
		id := f.liveSend(sender.handle, channel, []string{recipient.id}, "between other members "+phase, "normal")
		// Independent normal person read establishes channel visibility and
		// that the target message is neither from nor addressed to the viewer.
		r := f.liveRequest("GET", "/v1/messages/"+id, person, nil, "")
		liveSetupCheck(t, r, 200, "")
		var message struct {
			ID         string   `json:"id"`
			Sender     string   `json:"sender_member_id"`
			Channel    string   `json:"channel_id"`
			Recipients []string `json:"recipient_member_ids"`
		}
		if json.Unmarshal(r.body, &message) != nil || message.ID != id || message.Sender != sender.id || message.Channel != channel || !reflect.DeepEqual(message.Recipients, []string{recipient.id}) {
			t.Fatalf("SETUP_FAILURE: target must be readable A-to-B channel mail, not person-addressed: %s", r.body)
		}
		liveSetupCheck(t, f.liveJSON("POST", "/v1/members/"+recipient.id+"/inbox:seen", recipient.handle, map[string]any{"ids": []string{id}}), 200, "")
		return id
	}
	assertPersonEvents := func(stream *ledger, id, phase string) {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if liveContains(stream, "message.accepted", id) && liveContains(stream, "message.read_state.updated", id) {
				t.Logf("person %s receives channel message and Seen for A-to-B id=%s; viewer=%s sender=%s recipient=%s", phase, id, personID, sender.id, recipient.id)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("PRODUCT_FAILURE: person's %s stream omitted other-members channel message/Seen id=%s (message=%v Seen=%v): %s", phase, id,
			liveContains(stream, "message.accepted", id), liveContains(stream, "message.read_state.updated", id), stream.text())
	}
	barrier := func(phase string) string {
		return f.liveSend(sender.handle, channel, []string{personID}, fmt.Sprintf("person stream health %s", phase), "normal")
	}

	cursor := f.through(person)
	replayedID := otherMembersMessage("replay")
	replayBarrier := barrier("replay")
	replay := f.openLedger(person, cursor)
	// This addressed control remains visible with the recipient filter active, distinguishing
	// broken addressing-filter semantics from a stream that never opened.
	f.livePositiveControl(replay, []string{replayBarrier})
	assertPersonEvents(replay, replayedID, "replay")

	live := f.openLedger(person, f.through(person))
	liveID := otherMembersMessage("live")
	liveBarrier := barrier("live")
	f.livePositiveControl(live, []string{liveBarrier})
	assertPersonEvents(live, liveID, "live")
}
