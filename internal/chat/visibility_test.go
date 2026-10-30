package chat

import "testing"

// R-20: the SQL and Go seams must agree for every viewer class, including a
// service carrying a member ID. Empty viewers never acquire private access.
func TestChannelVisibilityTable(t *testing.T) {
	r := newRoomFixture(t)
	owner := mustAttachAgent(t, r, "private-owner")
	other := mustAttachAgent(t, r, "private-other")
	channel, err := r.repo.CreateChannel(r.ctx, r.actor, "private-fixture", "private-fixture", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.DB().Exec(`UPDATE channels SET kind='private_mail',private_member_id=? WHERE channel_id=?`, owner.Member.ID, channel.ID); err != nil {
		t.Fatal(err)
	}
	private := Channel{ID: channel.ID, Kind: "private_mail", PrivateMemberID: owner.Member.ID}
	for _, tc := range []struct {
		name   string
		viewer EventViewer
		want   bool
	}{
		{"owner agent", EventViewer{MemberID: owner.Member.ID, Kind: ViewerAgent}, true},
		{"owner person", EventViewer{MemberID: owner.Member.ID, Kind: ViewerPerson}, true},
		{"other member", EventViewer{MemberID: other.Member.ID, Kind: ViewerAgent}, false},
		{"operator without member", EventViewer{}, false},
		{"service", EventViewer{Kind: ViewerService}, false},
		{"service with member", EventViewer{MemberID: owner.Member.ID, Kind: ViewerService}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := canReadChannel(tc.viewer, private); got != tc.want {
				t.Fatalf("Go visibility=%v, want %v", got, tc.want)
			}
			predicate, args := readableChannelSQL("c", tc.viewer)
			var got bool
			args = append(args, private.ID)
			if err := r.store.DB().QueryRow(`SELECT `+predicate+` FROM channels c WHERE channel_id=?`, args...).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("SQL visibility=%v, want %v", got, tc.want)
			}
			if !canReadChannel(tc.viewer, Channel{Kind: "room"}) {
				t.Fatal("room access was narrowed")
			}
		})
	}
}
