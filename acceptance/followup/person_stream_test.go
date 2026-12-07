//go:build acceptance

package followup

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// room-side slice supplement: a person's stream follows channel visibility,
// Including messages between other members. Agent-viewer visibility is not asserted.
func TestPersonStreamIncludesOtherMembersChannelMessages(t *testing.T) {
	f, person := p4Room(t)
	sender := f.p4Actor("person-stream-sender")
	recipient := f.p4Actor("person-stream-recipient")
	channel := f.channelID(person)

	// Prove that this attached operator's event viewer is the actual person,
	// not an unkeyed service/operator session with no acting member.
	heartbeat := f.p4JSON("POST", "/v1/session:heartbeat", person, nil)
	p4SetupCheck(t, heartbeat, 200, "")
	var session struct {
		Session struct {
			Role           string `json:"role"`
			ActingMemberID string `json:"acting_member_id"`
		} `json:"session"`
	}
	if json.Unmarshal(heartbeat.body, &session) != nil || session.Session.Role != "operator" || session.Session.ActingMemberID == "" {
		t.Fatalf("P4A_SETUP_FAILURE: attached person session identity: %s", heartbeat.body)
	}
	personID := session.Session.ActingMemberID
	isPerson := false
	for _, member := range f.members(person) {
		if member.ID == personID && member.Kind == "human" {
			isPerson = true
		}
	}
	if !isPerson || personID == sender.id || personID == recipient.id {
		t.Fatal("P4A_SETUP_FAILURE: stream viewer must be a distinct human member")
	}

	otherMembersMessage := func(phase string) string {
		id := f.p4Send(sender.handle, channel, []string{recipient.id}, "between other members "+phase, "normal")
		// Independent normal person read establishes channel visibility and
		// that the target message is neither from nor addressed to the viewer.
		r := f.p4Request("GET", "/v1/messages/"+id, person, nil, "")
		p4SetupCheck(t, r, 200, "")
		var message struct {
			ID         string   `json:"id"`
			Sender     string   `json:"sender_member_id"`
			Channel    string   `json:"channel_id"`
			Recipients []string `json:"recipient_member_ids"`
		}
		if json.Unmarshal(r.body, &message) != nil || message.ID != id || message.Sender != sender.id || message.Channel != channel || !reflect.DeepEqual(message.Recipients, []string{recipient.id}) {
			t.Fatalf("P4A_SETUP_FAILURE: target must be readable A-to-B channel mail, not person-addressed: %s", r.body)
		}
		p4SetupCheck(t, f.p4JSON("POST", "/v1/members/"+recipient.id+"/inbox:seen", recipient.handle, map[string]any{"ids": []string{id}}), 200, "")
		return id
	}
	assertPersonEvents := func(stream *ledger, id, phase string) {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if p4Contains(stream, "message.accepted", id) && p4Contains(stream, "message.read_state.updated", id) {
				t.Logf("C27 person %s receives channel message and Seen for A-to-B id=%s; viewer=%s sender=%s recipient=%s", phase, id, personID, sender.id, recipient.id)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("P4A_PRODUCT_FAILURE: person's %s stream omitted other-members channel message/Seen id=%s (message=%v Seen=%v): %s", phase, id,
			p4Contains(stream, "message.accepted", id), p4Contains(stream, "message.read_state.updated", id), stream.text())
	}
	barrier := func(phase string) string {
		return f.p4Send(sender.handle, channel, []string{personID}, fmt.Sprintf("person stream health %s", phase), "normal")
	}

	cursor := f.through(person)
	replayedID := otherMembersMessage("replay")
	replayBarrier := barrier("replay")
	replay := f.openLedger(person, cursor)
	// This addressed control remains visible with the recipient filter active, distinguishing
	// broken addressing-filter semantics from a stream that never opened.
	f.p4PositiveControl(replay, []string{replayBarrier})
	assertPersonEvents(replay, replayedID, "replay")

	live := f.openLedger(person, f.through(person))
	liveID := otherMembersMessage("live")
	liveBarrier := barrier("live")
	f.p4PositiveControl(live, []string{liveBarrier})
	assertPersonEvents(live, liveID, "live")
}
