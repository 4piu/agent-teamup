package worker

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type reviewerNextModelRoom struct {
	*nextModelRoom
	failResult     bool
	idleBeforeDone bool
	done           bool
}

func (r *reviewerNextModelRoom) PostCommandResult(ctx context.Context, id string, result teamup.WorkerCommandResult) error {
	if r.failResult {
		return errors.New("room temporarily unavailable")
	}
	if err := r.nextModelRoom.PostCommandResult(ctx, id, result); err != nil {
		return err
	}
	if id == "change" {
		r.done = true
	}
	return nil
}

func (r *reviewerNextModelRoom) PutWorkerReport(ctx context.Context, member string, body json.RawMessage) error {
	var report teamup.WorkerReport
	if err := json.Unmarshal(body, &report); err != nil {
		return err
	}
	if report.State == "running" && value(report.SubState) == "idle" && !r.done {
		r.idleBeforeDone = true
	}
	return r.nextModelRoom.PutWorkerReport(ctx, member, body)
}

func TestReviewerNextModelResultAdmissionBeforeIdle(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "accepted"
		if fail {
			name = "unavailable"
		}
		t.Run(name, func(t *testing.T) {
			a, _, _, room := nextModelFixture(t)
			r := &reviewerNextModelRoom{nextModelRoom: room, failResult: fail}
			a.room = r
			c := modelCommand("change", "second")
			mustEvent(t, a, ActorEvent{Command: &c})
			mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Idle}})
			if r.idleBeforeDone {
				t.Fatal("room received running/idle before admitting the waiting model command's result")
			}
		})
	}
}
