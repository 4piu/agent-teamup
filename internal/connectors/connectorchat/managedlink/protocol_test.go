package managedlink

import (
	"bufio"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func TestManagedLinkFrameBoundsAndUTF8(t *testing.T) {
	for _, raw := range []string{
		`{"type":"welcome","protocol":1,"extra":true}` + "\n",
		`{"type":"welcome","protocol":1} {}` + "\n",
		"{\"type\":\"\xff\"}\n",
		strings.Repeat(" ", managedLinkMaximumFrame) + "{}\n",
	} {
		if _, err := readManagedLinkFrame(bufio.NewReaderSize(strings.NewReader(raw), managedLinkMaximumFrame+2)); err == nil {
			t.Fatal("invalid frame accepted")
		}
	}
}

type managedMemberRoom struct{ member connectorchat.Member }

func (r *managedMemberRoom) OwnMember() connectorchat.Member { return r.member }
func TestManagedDeliveryGateUsesHostWorkerState(t *testing.T) {
	idle, busy := "idle", "busy"
	room := &managedMemberRoom{}
	port := &managedDeliveryPort{room: room}
	for _, test := range []struct {
		worker *connectorchat.MemberWorker
		busy   bool
	}{
		{nil, true}, {&connectorchat.MemberWorker{State: "starting"}, true},
		{&connectorchat.MemberWorker{State: "running", SubState: &busy}, true},
		{&connectorchat.MemberWorker{State: "running", SubState: &idle}, false},
	} {
		room.member.Worker = test.worker
		if state := port.State(); state.Busy != test.busy || state.CanSteer {
			t.Fatalf("state=%+v", state)
		}
	}
}

// B-5: the same batch is landed again, with its next attempt.
func TestManagedPortReplaysTheSameBatchID(t *testing.T) {
	if (&managedDeliveryPort{}).ReplayMode() != localroom.ReplaySameID {
		t.Fatal("a re-landing must keep the batch ID")
	}
}
