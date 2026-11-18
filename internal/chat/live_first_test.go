package chat

import "testing"

// A live change made before, during or after a stream's registration and
// capture reaches the stream through exactly one of the snapshot and the
// buffer (room.md L-1).
func TestLiveChangeRacingRegistrationIsInExactlyOneOfSnapshotAndBuffer(t *testing.T) {
	hub := newRuntimeHub(t)
	add := func(id string) {
		hub.replaceMember(id, true, "session-"+id, true, Member{ID: id, Kind: MemberAgent, Membership: MemberActive})
	}
	add("before")
	registration, err := hub.register("stream", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	add("during")
	snapshot, err := hub.capture(registration)
	if err != nil {
		t.Fatal(err)
	}
	add("after")
	buffered, err := hub.drain(registration)
	if err != nil {
		t.Fatal(err)
	}
	inSnapshot := map[string]int{}
	for _, member := range snapshot.Members {
		inSnapshot[member.MemberID]++
	}
	inBuffer := map[string]int{}
	for _, event := range buffered {
		if event.Member != nil {
			inBuffer[event.Member.MemberID]++
		}
	}
	for id, wantSnapshot := range map[string]bool{"before": true, "during": true, "after": false} {
		if got := inSnapshot[id]; (got == 1) != wantSnapshot || got > 1 {
			t.Errorf("%s: in snapshot %d times, want present=%v", id, got, wantSnapshot)
		}
		if got := inBuffer[id]; (got == 1) == wantSnapshot || got > 1 {
			t.Errorf("%s: in buffer %d times, want present=%v", id, got, !wantSnapshot)
		}
	}
}

// Every stream registers and captures its first live snapshot together,
// including one that resumes from a recent cursor (room.md L-1).
func TestRegisterLiveCursorCapturesSnapshotWithoutReset(t *testing.T) {
	room := longLeaseRoom(t)
	first := addEvents(t, room, 20)
	registration, _, live, _, reset, err := room.repo.RegisterLiveCursor(room.ctx, room.operator.Handle, first-10, true)
	if err != nil || reset {
		t.Fatalf("register = reset %v, %v", reset, err)
	}
	defer room.repo.UnregisterLive(registration)
	if len(live.Members) == 0 {
		t.Fatal("a resumed stream got no live snapshot")
	}
}
