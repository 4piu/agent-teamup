package chat

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestChannelCohortReadVersusDeleteUsesOneSnapshot(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "cohort-snapshot", "engineering", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := mustAttachAgent(t, room, "cohort-reader")
	cohort, err := room.repo.SetChannelCohort(room.ctx, room.actor, channel.ID, channel.Revision, []string{agent.Member.ID})
	if err != nil {
		t.Fatal(err)
	}
	reached, release := make(chan struct{}), make(chan struct{})
	type result struct {
		ids []string
		err error
	}
	read := make(chan result, 1)
	go func() {
		ids, err := room.repo.getChannelCohortSnapshot(room.ctx, EventViewer{}, channel.ID, func() { close(reached); <-release })
		read <- result{ids, err}
	}()
	select {
	case <-reached:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("cohort read did not establish its channel snapshot")
	}
	err = room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, cohort.Channel.Revision, nil)
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case captured := <-read:
		if captured.err != nil || !reflect.DeepEqual(captured.ids, cohort.MemberIDs) {
			t.Fatalf("cohort torn across delete: ids=%v err=%v original=%v", captured.ids, captured.err, cohort.MemberIDs)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cohort read did not finish")
	}
	if _, err := room.repo.GetChannelCohort(room.ctx, EventViewer{}, channel.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("post-delete cohort read=%v, want not found", err)
	}
}
