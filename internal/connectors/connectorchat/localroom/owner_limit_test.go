package localroom

import (
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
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
				f.advance(time.Second)
			}
			reset := f.clock().Add(time.Minute)
			f.observeLimit(LimitObservation{Source: "opencode", ResetsAt: &reset})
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

type limitReference struct {
	delivered, sent    int
	unsettled          [][]string
	owed               []string
	holdSince, retryAt time.Time
	resetsAt           *time.Time
	refused            bool
	tryNow, paused     bool
	policy             string
}

type modelLanding struct {
	note bool
	ids  []string
}

func (m *limitReference) evaluate(now time.Time) *modelLanding {
	if m.paused {
		return nil
	}
	var note bool
	if !m.holdSince.IsZero() {
		if !m.tryNow && (m.policy == "never" || now.Before(m.retryAt)) {
			return nil
		}
		note = m.tryNow || m.policy == "always" || m.refused || len(m.owed) > 0 || m.delivered != m.sent
		m.holdSince, m.tryNow = time.Time{}, false
	}
	ids := append([]string(nil), m.owed...)
	for seq := m.delivered + 1; seq <= m.sent; seq++ {
		ids = append(ids, actorTestID(seq))
	}
	if len(ids) == 0 && !note {
		return nil
	}
	m.owed = nil
	m.delivered = m.sent
	m.unsettled = append(m.unsettled, slices.Clone(ids))
	return &modelLanding{note: note, ids: ids}
}

func TestOwnerLimitModel(t *testing.T) {
	for seed := int64(0); seed < 1000; seed++ {
		t.Run(strconv.FormatInt(seed, 10), func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed))
			f := newActorFixture(t)
			subject := "owner-thread"
			f.room.attachment.NativeSubject = subject
			activePolicy := settings.Defaults()
			activePolicy.LimitRetryIntervalMS = 60_000
			changePolicy := func(value string) {
				activePolicy.LimitResume = value
				snapshot, err := settings.NewSnapshot(activePolicy)
				if err != nil {
					t.Fatal(err)
				}
				f.room.session.settings = snapshot
			}
			model := limitReference{policy: "always"}
			changePolicy(model.policy)
			for step := 0; step < 20; step++ {
				now := f.advance(time.Second)
				operation := rng.Intn(11)
				switch operation {
				case 0, 1:
					model.sent++
					f.add("urgent", 20)
				case 2, 3:
					var reset *time.Time
					model.retryAt = now.Add(time.Minute)
					if operation == 3 {
						value := now.Add(time.Duration(20+rng.Intn(100)) * time.Second)
						reset = &value
						if value.Before(model.retryAt) {
							model.retryAt = value
						}
					}
					model.resetsAt = reset
					if model.holdSince.IsZero() {
						model.holdSince = now
						model.refused = len(model.unsettled) > 0
						for _, batch := range model.unsettled {
							for _, id := range batch {
								if !slices.Contains(model.owed, id) {
									model.owed = append(model.owed, id)
								}
							}
						}
						model.unsettled = nil
					}
					f.observeLimit(LimitObservation{Source: "opencode", ResetsAt: reset})
				case 4:
					model.holdSince, model.tryNow = time.Time{}, false
					if len(model.unsettled) > 0 {
						model.unsettled = model.unsettled[1:]
					}
					f.observeLimit(LimitObservation{Succeeded: true})
				case 5:
					model.holdSince, model.tryNow = time.Time{}, false
					f.observeLimit(LimitObservation{PersonStarted: true})
				case 6:
					if !model.holdSince.IsZero() {
						model.tryNow = true
					}
					f.actor.handle(f.room.ctx, deliveryEvent{kind: "limit-retry", generation: f.room.SessionGeneration()})
				case 7:
					model.policy = []string{"always", "mail", "never"}[rng.Intn(3)]
					changePolicy(model.policy)
				case 8:
					f.newActor()
				case 9:
					old := f.room.attachment.NativeSubject
					subject += "x"
					f.room.attachment.NativeSubject = subject
					f.room.session.generation++
					f.newActor()
					f.observeLimit(LimitObservation{Subject: old, Source: "opencode"})
					model.holdSince, model.unsettled, model.tryNow = time.Time{}, nil, false
				case 10:
					if rng.Intn(2) == 0 {
						now = f.advance(70 * time.Second)
					} else {
						model.paused = !model.paused
						f.pause(model.paused)
					}
				}
				before := f.port.submissions
				expected := model.evaluate(now)
				f.pump()
				record := f.actor.record
				if record.DeliveredThrough != int64(model.delivered) || !slices.Equal(record.LimitReplay, model.owed) || (record.LimitHold == nil) != model.holdSince.IsZero() || record.LimitTryNow != model.tryNow {
					t.Fatalf("step %d op %d record=%+v model=%+v", step, operation, record, model)
				}
				if len(record.LimitAccepted) != len(model.unsettled) {
					t.Fatalf("step %d op %d accepted=%v want %v", step, operation, record.LimitAccepted, model.unsettled)
				}
				for i, batch := range record.LimitAccepted {
					if !slices.Equal(batch.Shown, model.unsettled[i]) {
						t.Fatalf("step %d op %d accepted[%d]=%v want %v", step, operation, i, batch.Shown, model.unsettled[i])
					}
				}
				if hold := record.LimitHold; hold != nil && (!hold.Since.Equal(model.holdSince) || !hold.RetryAt.Equal(model.retryAt) ||
					!sameReset(hold.ResetsAt, model.resetsAt) || record.LimitSubject != subject || (hold.Refused != nil) != model.refused) {
					t.Fatalf("step %d op %d hold=%+v model=%+v", step, operation, hold, model)
				}
				if expected == nil {
					if f.port.submissions != before {
						t.Fatalf("step %d op %d unexpected landing %q", step, operation, f.port.prompts[before].Text)
					}
					continue
				}
				if f.port.submissions != before+1 {
					t.Fatalf("step %d op %d got %d landings, want one", step, operation, f.port.submissions-before)
				}
				prompt := f.port.prompts[before]
				if prompt.Resume != expected.note {
					t.Fatalf("step %d unexpected note flag: %q", step, prompt.Text)
				}
				var ids []string
				for _, line := range strings.Split(prompt.Text, "\n") {
					if rest, ok := strings.CutPrefix(line, "— msg_"); ok {
						id, _, _ := strings.Cut(rest, " ")
						ids = append(ids, "msg_"+id)
					}
				}
				if !slices.Equal(ids, expected.ids) {
					t.Fatalf("step %d shown=%v want=%v", step, ids, expected.ids)
				}
			}
		})
	}
}

func sameReset(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func TestOwnerLimitBeforeNativeAdmissionConfirmation(t *testing.T) {
	f := newActorFixture(t)
	f.room.attachment.NativeSubject = "thread"
	f.port.reportNativeID = true
	f.add("urgent", 20)
	f.actor.step(f.room.ctx, f.clock())
	var confirmation deliveryEvent
	select {
	case confirmation = <-f.actor.events:
	case <-time.After(time.Second):
		t.Fatal("native call did not return")
	}
	f.advance(time.Second)
	reset := f.clock().Add(time.Minute)
	f.observeLimit(LimitObservation{Source: "opencode", ResetsAt: &reset, Waiting: []string{actorTestID(2)}})
	if f.actor.record.Batch == nil || len(f.actor.record.LimitAccepted) != 0 {
		t.Fatal("unrelated intake ID confirmed the in-flight batch")
	}
	f.actor.handle(f.room.ctx, confirmation)
	if f.actor.record.DeliveredThrough != 0 {
		t.Fatal("late native confirmation advanced a held cursor")
	}
	f.add("urgent", 20)
	f.advance(time.Minute)
	f.pump()
	if f.port.submissions != 2 || f.actor.record.DeliveredThrough != 2 {
		t.Fatalf("submissions=%d record=%+v", f.port.submissions, f.actor.record)
	}
	prompt := f.port.prompts[1].Text
	for seq := 1; seq <= 2; seq++ {
		if strings.Count(prompt, actorTestID(seq)) != 1 {
			t.Fatalf("message %d should appear once: %s", seq, prompt)
		}
	}
}

func TestOwnerLimitResumeLeavesOverflowForNormalDelivery(t *testing.T) {
	f := newActorFixture(t)
	f.room.attachment.NativeSubject = "thread"
	f.add("urgent", 20)
	f.pump()
	reset := f.advance(time.Second).Add(time.Minute)
	f.observeLimit(LimitObservation{Source: "opencode", ResetsAt: &reset})
	f.add("urgent", 20)
	f.add("urgent", 20)
	f.port.capacity = int64(f.port.EncodedSize(f.port.prompts[0])) + 190
	f.advance(time.Minute)
	f.pump()
	if f.port.submissions < 3 || !f.port.prompts[1].Resume ||
		!strings.Contains(f.port.prompts[1].Text, actorTestID(1)) {
		t.Fatalf("expected resume with refused mail and normal overflow: %+v", f.port.prompts)
	}
	for seq := 1; seq <= 3; seq++ {
		count := 0
		for _, prompt := range f.port.prompts[1:] {
			count += strings.Count(prompt.Text, actorTestID(seq))
		}
		if count != 1 {
			t.Fatalf("message %d appeared %d times after the hold: %+v", seq, count, f.port.prompts)
		}
	}
}

func TestOwnerLimitReplacementDropsSavedNoteAndKeepsOwedMail(t *testing.T) {
	f := newActorFixture(t)
	f.room.attachment.NativeSubject = "first"
	f.add("urgent", 20)
	f.pump()
	f.advance(time.Second)
	f.observeLimit(LimitObservation{Source: "opencode"})
	f.port.state.Busy = true
	f.actor.planLimitLanding(f.room.ctx, f.actor.record.Clone(), f.actor.summary, true)
	if f.actor.record.Batch == nil || !f.actor.record.Batch.Resume || f.port.submissions != 1 {
		t.Fatalf("resume note should be saved while native admission is blocked: %+v", f.actor.record)
	}
	f.room.attachment.NativeSubject = "replacement"
	f.room.session.generation++
	f.port.state.Busy = false
	f.newActor()
	f.pump()
	if f.port.submissions != 2 || f.port.prompts[1].Resume || !strings.Contains(f.port.prompts[1].Text, actorTestID(1)) {
		t.Fatalf("replacement should receive the owed mail without a note: %+v", f.port.prompts)
	}
}

func TestOwnerLimitResetEvidenceUsesLatestRefusalTime(t *testing.T) {
	f := newActorFixture(t)
	f.room.attachment.NativeSubject = "thread"
	f.observeLimit(LimitObservation{Source: "codex"})
	refusedAt := f.advance(30 * time.Second)
	f.observeLimit(LimitObservation{Source: "codex"})
	f.advance(time.Second)
	f.observeLimit(LimitObservation{Source: "codex", ResetOnly: true, RefusalAt: refusedAt})
	hold := f.actor.record.LimitHold
	want := refusedAt.Add(time.Duration(f.room.deliverySettings().LimitRetryIntervalMS) * time.Millisecond)
	if hold.ResetsAt != nil || !hold.RetryAt.Equal(want) {
		t.Fatalf("hold=%+v, retry should be %v", hold, want)
	}
}

func TestOwnerLimitSuccessWhileNextAdmissionIsPending(t *testing.T) {
	for _, scenario := range []struct {
		name            string
		secondSucceeded bool
		receiptFirst    bool
	}{
		{name: "previous turn ends"},
		{name: "both turns end", secondSucceeded: true},
		{name: "receipt before previous turn ends", receiptFirst: true},
		{name: "receipt before both turns end", receiptFirst: true, secondSucceeded: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f := newActorFixture(t)
			f.room.attachment.NativeSubject = "thread"
			if !scenario.secondSucceeded {
				cfg := settings.Defaults()
				cfg.LimitResume = "mail"
				snapshot, err := settings.NewSnapshot(cfg)
				if err != nil {
					t.Fatal(err)
				}
				f.room.session.settings = snapshot
			}
			f.add("urgent", 20)
			f.pump()

			f.advance(time.Second)
			f.add("urgent", 20)
			f.actor.step(f.room.ctx, f.clock())
			var confirmation deliveryEvent
			select {
			case confirmation = <-f.actor.events:
			case <-time.After(time.Second):
				t.Fatal("missing second native admission")
			}

			if scenario.receiptFirst {
				f.actor.handle(f.room.ctx, confirmation)
			}
			f.advance(time.Second)
			f.observeLimit(LimitObservation{Succeeded: true})
			// A repeated report of the same completion does not settle B.
			f.observeLimit(LimitObservation{Succeeded: true})
			if scenario.secondSucceeded {
				f.advance(time.Second)
				f.observeLimit(LimitObservation{Succeeded: true})
			}
			if !scenario.receiptFirst {
				f.actor.handle(f.room.ctx, confirmation)
			}
			if got := f.actor.record.DeliveredThrough; got != 2 {
				t.Fatalf("delivered through %d, want 2", got)
			}

			f.newActor()
			reset := f.advance(time.Second).Add(time.Minute)
			f.observeLimit(LimitObservation{Source: "opencode", ResetsAt: &reset})
			f.advance(time.Minute)
			f.pump()
			if f.port.submissions != 3 {
				t.Fatalf("landings=%d, want two ordinary and one resume", f.port.submissions)
			}
			prompt := f.port.prompts[2]
			if !prompt.Resume || strings.Contains(prompt.Text, actorTestID(1)) ||
				strings.Contains(prompt.Text, actorTestID(2)) == scenario.secondSucceeded {
				t.Fatalf("resume should replay only unsettled mail: %q", prompt.Text)
			}
		})
	}
}

func TestOwnerLimitReplaysUnsettledBatchesInOrderAfterRestart(t *testing.T) {
	f := newActorFixture(t)
	f.room.attachment.NativeSubject = "thread"
	for range 3 {
		f.add("urgent", 20)
		f.pump()
		f.advance(time.Second)
	}
	f.newActor()
	reset := f.clock().Add(time.Minute)
	f.observeLimit(LimitObservation{Source: "codex", ResetsAt: &reset})
	f.newActor()
	f.advance(time.Minute)
	f.pump()
	if f.port.submissions != 4 || !f.port.prompts[3].Resume {
		t.Fatalf("expected one resume after three native admissions: %+v", f.port.prompts)
	}
	prompt := f.port.prompts[3].Text
	last := -1
	for seq := 1; seq <= 3; seq++ {
		index := strings.Index(prompt, actorTestID(seq))
		if index <= last || strings.Count(prompt, actorTestID(seq)) != 1 {
			t.Fatalf("message %d should occur in acceptance order: %q", seq, prompt)
		}
		last = index
	}
}

func TestOwnerLimitUsesNativeTakeAndWaitingEvidence(t *testing.T) {
	for _, scenario := range []struct {
		name                 string
		receiptBeforeHold    bool
		restartBeforeReceipt bool
	}{
		{name: "receipt before hold", receiptBeforeHold: true},
		{name: "receipt after hold"},
		{name: "restart before receipt", restartBeforeReceipt: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f := newActorFixture(t)
			f.room.attachment.NativeSubject = "thread"
			f.port.reportNativeID = true
			for range 2 {
				f.add("urgent", 20)
				f.pump()
				f.advance(time.Second)
			}
			// The app names B even though A was admitted first.
			f.observeLimit(LimitObservation{Succeeded: true, Taken: []string{"msg_" + f.port.prompts[1].BatchID[4:]}})
			f.advance(time.Second)
			f.add("urgent", 20)
			f.actor.step(f.room.ctx, f.clock())
			var receipt deliveryEvent
			select {
			case receipt = <-f.actor.events:
			case <-time.After(time.Second):
				t.Fatal("missing third native admission")
			}
			if scenario.receiptBeforeHold {
				f.actor.handle(f.room.ctx, receipt)
			}
			reset := f.advance(time.Second).Add(time.Minute)
			f.observeLimit(LimitObservation{Source: "opencode", ResetsAt: &reset, Waiting: []string{receipt.result.NativeID}})
			if !scenario.receiptBeforeHold && !scenario.restartBeforeReceipt {
				f.actor.handle(f.room.ctx, receipt)
			}
			wantCursor := int64(2)
			if scenario.receiptBeforeHold {
				wantCursor = 3
			}
			if r := f.actor.record; r.Batch != nil || r.DeliveredThrough != wantCursor || len(r.LimitAccepted) != 1 ||
				r.LimitAccepted[0].NativeID != receipt.result.NativeID || !slices.Equal(r.LimitReplay, []string{actorTestID(1)}) {
				t.Fatalf("held record should still owe A and reflect C waiting natively: %+v", r)
			}
			f.newActor()
			f.advance(time.Minute)
			f.pump()
			if f.port.submissions != 4 || f.actor.record.DeliveredThrough != 3 {
				t.Fatalf("expected a single resume after the hold: %+v", f.port.prompts)
			}
			prompt := f.port.prompts[3].Text
			if queued := f.actor.record.LimitAccepted; len(queued) != 2 || queued[0].NativeID != receipt.result.NativeID {
				t.Fatalf("native waiting batch should remain first after resume: %+v", queued)
			}
			if !f.port.prompts[3].Resume || !strings.Contains(prompt, actorTestID(1)) ||
				strings.Contains(prompt, actorTestID(2)) || strings.Contains(prompt, actorTestID(3)) {
				t.Fatalf("resume should replay only A: %q", prompt)
			}
		})
	}
}

func TestOwnerLimitResumeWithWholeReadMail(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		policy    string
		manual    bool
		unread    bool
		wantNotes int
	}{
		{name: "mail only", policy: settings.LimitResumeWithMail},
		{name: "mail only with unread", policy: settings.LimitResumeWithMail, unread: true, wantNotes: 1},
		{name: "always", policy: settings.LimitResumeAlways, wantNotes: 1},
		{name: "try now", policy: settings.LimitResumeWithMail, manual: true, wantNotes: 1},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f := newActorFixture(t)
			f.room.attachment.NativeSubject = "thread"
			policy := settings.Defaults()
			policy.LimitResume = scenario.policy
			snapshot, err := settings.NewSnapshot(policy)
			if err != nil {
				t.Fatal(err)
			}
			f.room.session.settings = snapshot
			reset := f.clock().Add(time.Minute)
			f.observeLimit(LimitObservation{Source: "opencode", ResetsAt: &reset})
			f.add("urgent", 20)
			f.backend.allowedSeen[actorTestID(1)] = true
			f.actor.handle(f.room.ctx, deliveryEvent{kind: "read", items: []connectorchat.ReadAheadItem{
				{ID: actorTestID(1), Sequence: 1, Urgent: true},
			}})
			wantThrough := int64(1)
			if scenario.unread {
				f.add("urgent", 20)
				wantThrough++
			}
			if scenario.manual {
				f.actor.requestLimitRetry(f.room.ctx, f.room.SessionGeneration())
			} else {
				f.advance(time.Minute)
			}
			f.pump()
			if f.port.submissions != scenario.wantNotes || f.actor.record.LimitHold != nil ||
				f.actor.record.DeliveredThrough != wantThrough {
				t.Fatalf("landings=%d, want %d and a settled read window: %+v", f.port.submissions, scenario.wantNotes, f.actor.record)
			}
			if scenario.wantNotes != 0 {
				prompt := f.port.prompts[0]
				if !prompt.Resume || strings.Contains(prompt.Text, actorTestID(1)) ||
					strings.Contains(prompt.Text, actorTestID(2)) != scenario.unread {
					t.Fatalf("resume should carry only unread mail: %q", prompt.Text)
				}
			}
		})
	}
}
