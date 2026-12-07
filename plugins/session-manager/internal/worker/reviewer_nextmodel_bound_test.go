package worker

import (
	"fmt"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestReviewerNextModelResultWaitDoesNotBlockStopPastBound(t *testing.T) {
	for _, unavailable := range []bool{false, true} {
		t.Run(fmt.Sprintf("resultUnavailable=%v", unavailable), func(t *testing.T) {
			a, _, app, room := nextModelFixture(t)
			clock := time.Now()
			a.options.Now = func() time.Time { return clock }
			r := &reviewerNextModelRoom{nextModelRoom: room, failResult: unavailable}
			a.room = r
			change := modelCommand("change", "second")
			mustEvent(t, a, ActorEvent{Command: &change})
			mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
			if len(app.sets) != 1 || app.model != "second" {
				t.Fatalf("native operation has not completed: sets=%v model=%s", app.sets, app.model)
			}
			// The bound applies to later commands once the model change starts.
			// Both the native switch and read-back already completed above.
			clock = clock.Add(time.Minute)
			stop := cmd("stop", "stop")
			v := mustEvent(t, a, ActorEvent{Command: &stop})
			v = mustEvent(t, a, ActorEvent{Heartbeat: true})
			if v.Worker.State != "stopped" || app.stops != 1 {
				t.Fatalf("Stop blocked past the 30s model-operation bound: state=%s sub=%s operation=%s nativeStops=%d", v.Worker.State, value(v.Worker.SubState), v.OperationID, app.stops)
			}
		})
	}
}
