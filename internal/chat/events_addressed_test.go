package chat

import "testing"

func TestMemberMessageEventsProjectAddressedPerViewer(t *testing.T) {
	room := newRoomFixture(t)
	a := mustAttachAgent(t, room, "addressed-a")
	b := mustAttachAgent(t, room, "addressed-b")
	message := mustSend(t, room, basicMessageRequest(room, "addressed-event", []string{b.Member.ID})).Message
	for _, tc := range []struct {
		viewer EventViewer
		want   *bool
	}{
		{EventViewer{MemberID: a.Member.ID}, addressedBool(false)},
		{EventViewer{MemberID: b.Member.ID}, addressedBool(true)},
		{EventViewer{}, nil},
		{EventViewer{Kind: ViewerService}, nil},
	} {
		page, err := room.repo.ListPublicEvents(room.ctx, tc.viewer, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, e := range page.Events {
			if e.ResourceType == "message" && e.ResourceID == message.ID {
				found = true
				if tc.want == nil {
					if e.Addressed != nil {
						t.Fatal("operator/service projection carries addressed")
					}
				} else if e.Addressed == nil || *e.Addressed != *tc.want {
					t.Fatalf("viewer %+v addressed %+v", tc.viewer, e.Addressed)
				}
			}
		}
		if !found {
			t.Fatal("visible message missing")
		}
	}
}
func addressedBool(v bool) *bool { return &v }
