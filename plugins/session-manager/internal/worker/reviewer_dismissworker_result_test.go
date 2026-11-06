package worker

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type reviewerDismissResultRoom struct {
	dismissRoom
	failResult  bool
	resultCalls int
}

func (r *reviewerDismissResultRoom) PostCommandResult(ctx context.Context, id string, result teamup.WorkerCommandResult) error {
	r.resultCalls++
	if r.failResult {
		return errors.New("result endpoint unavailable")
	}
	return r.actorRoom.PostCommandResult(ctx, id, result)
}

func TestReviewerDismissWorkerRemoveOutcomeReplay(t *testing.T) {
	for _, refusedReport := range []bool{false, true} {
		for _, lostResult := range []bool{false, true} {
			name := "report_accepted"
			if refusedReport {
				name = "member_removed"
			}
			if lostResult {
				name += "/result_unavailable"
			} else {
				name += "/result_accepted"
			}
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				s, _ := openActorStore(t)
				w := sampleWorker()
				w.State, w.RunSwitch, w.SubState = "running", "run", stringPtr("idle")
				if err := s.save(ctx, &w, nil); err != nil {
					t.Fatal(err)
				}
				room := &reviewerDismissResultRoom{failResult: lostResult}
				if refusedReport {
					room.dismissed = w.MemberID
				}
				c := cmd("remove", "remove")
				c.Args = []byte(`{"conversation":"keep"}`)
				room.commands = []teamup.HostCommand{c}
				clock := int64(100)
				now := func() time.Time { return time.Unix(clock, 0) }
				app := &dismissApp{id: w.Adapter, options: []string{"keep"}}
				h, err := NewHost(ctx, s, room, func(ctx context.Context, w WorkerRecord) (*Actor, error) {
					return newActor(ctx, s, w, app, room, ActorOptions{AppName: "Claude Code", Now: now})
				}, func(context.Context, teamup.HostCommand) (WorkerRecord, error) {
					t.Fatal("unexpected reserve")
					return WorkerRecord{}, nil
				}, now)
				if err != nil {
					t.Fatal(err)
				}
				defer h.Close()
				if err = h.Connect(ctx, teamup.HostCapabilityReport{}); err != nil {
					t.Fatal(err)
				}
				if _, err = s.loadWorker(ctx, w.MemberID); !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("remove did not delete row: %v", err)
				}
				saved, err := s.loadOutcome(ctx, c.ID)
				if err != nil {
					t.Fatal(err)
				}
				if lostResult && saved.AckedAtUS != nil {
					t.Fatal("failed result was acknowledged")
				}
				room.failResult = false
				clock++
				if err = h.Connect(ctx, teamup.HostCapabilityReport{}); err != nil {
					t.Fatal(err)
				}
				saved, err = s.loadOutcome(ctx, c.ID)
				if err != nil {
					t.Fatal(err)
				}
				if saved.AckedAtUS == nil {
					t.Errorf("remove result never replayed after endpoint recovered: calls=%d", room.resultCalls)
				}
				room.commands = nil
				clock++
				if err = h.Connect(ctx, teamup.HostCapabilityReport{}); err != nil {
					t.Fatal(err)
				}
				if _, err = s.loadOutcome(ctx, c.ID); !errors.Is(err, sql.ErrNoRows) {
					t.Errorf("acknowledged remove outcome not reconciled: %v", err)
				}
				if len(h.actors) != 0 {
					t.Errorf("removed actor retained: actors=%d", len(h.actors))
				}
			})
		}
	}
}
