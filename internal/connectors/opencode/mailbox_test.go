package opencode

import (
	"context"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

type retiringWakeRoom struct {
	current         bool
	fence           string
	calls           int
	retireAtPrepare bool
	retireAtFence   bool
}

func (room *retiringWakeRoom) NextMailboxWake(context.Context) (connectorchat.MailboxWake, error) {
	room.calls++
	if room.calls == 1 {
		return connectorchat.MailboxWake{Generation: 1, Kind: "normal"}, nil
	}
	return connectorchat.MailboxWake{}, context.Canceled
}

func (room *retiringWakeRoom) IsCurrentSession(uint64) bool { return room.current }
func (room *retiringWakeRoom) DeliveryFenceState(context.Context) (string, error) {
	if room.retireAtFence {
		room.current = false
	}
	return room.fence, nil
}
func (room *retiringWakeRoom) PrepareWakePrompt(context.Context, connectorchat.MailboxWake) connectorchat.WakePrompt {
	if room.retireAtPrepare {
		room.current = false
	}
	return connectorchat.WakePrompt{Summary: "short", Content: "private old-session mail"}
}

func TestMailboxWakeRetiredDuringFinalFenceReadNeverSubmits(t *testing.T) {
	room := &retiringWakeRoom{current: true, fence: "released", retireAtFence: true}
	var submitted []mailboxWakeEvent
	runMailboxWakes(context.Background(), room, func(wake mailboxWakeEvent) { submitted = append(submitted, wake) })
	if len(submitted) != 0 {
		t.Fatalf("retired session submitted after final fence read: %+v", submitted)
	}
}

func TestMailboxWakeRetiredDuringPreparationNeverSubmits(t *testing.T) {
	room := &retiringWakeRoom{current: true, fence: "released", retireAtPrepare: true}
	var submitted []mailboxWakeEvent
	runMailboxWakes(context.Background(), room, func(wake mailboxWakeEvent) { submitted = append(submitted, wake) })
	if len(submitted) != 0 {
		t.Fatalf("retired session submitted after preparation: %+v", submitted)
	}
}

func TestMailboxWakeEventRetainsPreparedContentForRouteSelection(t *testing.T) {
	room := &retiringWakeRoom{current: true, fence: "released"}
	var submitted []mailboxWakeEvent
	runMailboxWakes(context.Background(), room, func(wake mailboxWakeEvent) { submitted = append(submitted, wake) })
	if len(submitted) != 1 || submitted[0].Prompt != "short" || submitted[0].Content != "private old-session mail" || submitted[0].Kind != "normal" {
		t.Fatalf("prepared wake event = %+v", submitted)
	}
}

func (room *retiringWakeRoom) OwnMember() connectorchat.Member {
	if room.retireAtFence {
		room.current = false
	}
	return connectorchat.Member{Membership: "active", MailPaused: room.fence != "released"}
}
