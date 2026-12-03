package localroom

import (
	"strings"
	"testing"
	"time"
)

func TestOwnerLimitResumeReplaysOnlyUnsettledMail(t *testing.T) {
	for _, successful := range []bool{false, true} {
		name := "refused"
		if successful {
			name = "settled"
		}
		t.Run(name, func(t *testing.T) {
			f := newActorFixture(t)
			f.room.attachment.NativeSubject = "thread"
			f.add("urgent", 30)
			f.pump()
			if successful {
				f.observeLimit(LimitObservation{Succeeded: true})
			}
			reset := f.clock().Add(time.Minute)
			f.observeLimit(LimitObservation{Source: "provider.quota", ResetsAt: &reset})
			f.add("urgent", 31)
			f.pump()
			if f.port.submissions != 1 || f.actor.record.DeliveredThrough != 1 || f.actor.record.LimitHold == nil {
				t.Fatalf("mail moved during hold: %+v", f.actor.record)
			}
			f.newActor()
			f.pump()
			f.advance(time.Minute)
			f.pump()
			if f.port.submissions != 2 || f.actor.record.LimitHold != nil || f.actor.record.DeliveredThrough != 2 {
				t.Fatalf("bad resume: submissions=%d record=%+v", f.port.submissions, f.actor.record)
			}
			prompt := f.port.prompts[1]
			if !prompt.Resume || !strings.Contains(prompt.Text, actorTestID(2)) || strings.Contains(prompt.Text, actorTestID(1)) == successful {
				t.Fatalf("bad note contents: %s", prompt.Text)
			}
		})
	}
}

func (f *actorFixture) observeLimit(o LimitObservation) {
	if o.Subject == "" {
		o.Subject = f.room.attachment.NativeSubject
	}
	if o.At.IsZero() {
		o.At = f.clock()
	}
	f.actor.handle(f.room.ctx, deliveryEvent{kind: "limit-observation", observed: o, generation: f.room.SessionGeneration()})
}
