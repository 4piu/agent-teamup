package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

// manyFinder answers by the record's native key and counts how often it is asked.
type manyFinder struct {
	byKey map[string]turnlog.Finding
	err   error
	calls int
	asked [][]string
}

func (f *manyFinder) Find(_ context.Context, turn turnlog.Turn) (turnlog.Finding, error) {
	return f.byKey[turn.NativeKey], f.err
}

func (f *manyFinder) FindMany(_ context.Context, turns []turnlog.Turn) (map[string]turnlog.FindResult, error) {
	f.calls++
	var keys []string
	out := map[string]turnlog.FindResult{}
	for _, turn := range turns {
		keys = append(keys, turn.NativeKey)
		out[turn.TurnID] = turnlog.FindResult{Finding: f.byKey[turn.NativeKey]}
	}
	f.asked = append(f.asked, keys)
	return out, f.err
}

var endedInHistory = turnlog.Terminal{Disposition: turnlog.Unmapped, NativeTerminal: "ended_in_history", At: time.Date(2026, 10, 21, 7, 0, 0, 0, time.UTC), Error: "the native history shows the turn ended"}

func submittedWake(t *testing.T, s *Store, b Binding) (id, key string) {
	t.Helper()
	input := newInput(t)
	id, err := s.Submit(context.Background(), wakeSubmission(b, input))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Admit(context.Background(), id, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	return id, input
}

// C-3: a submitted record the history shows only as absorbed into a turn that has ended is ended with the
// existing unmapped / ended_in_history pair and steered into that turn; one absorbed into a turn still running
// stays submitted; one scan answers the whole session.
func TestRestartSettlesAbsorbedRecordsWithTheirAbsorbingTurn(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_absorbed_restart")
	endedID, endedKey := submittedWake(t, s, b)
	runningID, runningKey := submittedWake(t, s, b)
	liveID, liveKey := submittedWake(t, s, b)
	finder := &manyFinder{byKey: map[string]turnlog.Finding{
		endedKey:   {Found: true, AbsorbedInto: "u-ended", Terminal: &endedInHistory, Session: turnlog.SessionPresent},
		runningKey: {Found: true, AbsorbedInto: "u-running", Session: turnlog.SessionPresent},
		liveKey:    {Found: true, Session: turnlog.SessionPresent},
	}}
	if _, err := s.Reconcile(ctx, turnlog.Reconciliation{Finders: map[string]turnlog.Finder{b.AdapterID: finder}}); err != nil {
		t.Fatal(err)
	}
	ended := turnOf(t, s, endedID)
	if ended.State != turnlog.StateEnded || ended.Disposition != turnlog.Unmapped || ended.NativeTerminal != "ended_in_history" || ended.SteeredInto != "u-ended" || ended.EndedAt == nil || !ended.EndedAt.Equal(endedInHistory.At) {
		t.Fatalf("absorbed into an ended turn = %+v", ended)
	}
	if running := turnOf(t, s, runningID); running.State != turnlog.StateSubmitted || running.SteeredInto != "u-running" {
		t.Fatalf("absorbed into a running turn = %+v", running)
	}
	if live := turnOf(t, s, liveID); live.State != turnlog.StateSubmitted || live.SteeredInto != "" {
		t.Fatalf("a record running in its own turn changed: %+v", live)
	}
	if finder.calls != 1 || len(finder.asked[0]) != 3 {
		t.Fatalf("the session was scanned %d times for %v", finder.calls, finder.asked)
	}
}

// C-5 and the live trigger: settling one session ends only what the history shows ended or absorbed into an ended
// turn. A record running in its own turn is untouched even when it carries a recorded fault, and another session is not
// asked.
func TestSettleOpenForSessionTouchesOnlyAbsorbedAndEndedRecords(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_absorbed_live")
	other := managed(t, s, "cmd_absorbed_other")
	absorbedID, absorbedKey := submittedWake(t, s, b)
	liveID, liveKey := submittedWake(t, s, b)
	otherID, otherKey := submittedWake(t, s, other)
	if err := s.Uncertain(ctx, liveID, "delivery_uncertain"); err != nil {
		t.Fatal(err)
	}
	finder := &manyFinder{byKey: map[string]turnlog.Finding{
		absorbedKey: {Found: true, AbsorbedInto: "u-1", Terminal: &endedInHistory},
		liveKey:     {Found: true},
		otherKey:    {Found: true, AbsorbedInto: "u-2", Terminal: &endedInHistory},
	}}
	readers := turnlog.Reconciliation{Finders: map[string]turnlog.Finder{b.AdapterID: finder}}
	before := turnOf(t, s, liveID)
	if _, err := s.SettleOpenForSession(ctx, b.ID, b.NativeLocator, readers); err != nil {
		t.Fatal(err)
	}
	if got := turnOf(t, s, absorbedID); got.State != turnlog.StateEnded || got.SteeredInto != "u-1" {
		t.Fatalf("absorbed record = %+v", got)
	}
	if after := turnOf(t, s, liveID); after.State != turnlog.StateSubmitted || after.Error != before.Error || after.SteeredInto != "" {
		t.Fatalf("a record running in its own turn changed: before %+v after %+v", before, after)
	}
	if got := turnOf(t, s, otherID); got.State != turnlog.StateSubmitted {
		t.Fatalf("another session's record was settled: %+v", got)
	}
	if finder.calls != 1 || len(finder.asked[0]) != 2 {
		t.Fatalf("scans = %d, asked %v", finder.calls, finder.asked)
	}
	// A pass for a session with nothing open asks nothing.
	if _, err := s.SettleOpenForSession(ctx, b.ID, "no-such-session", readers); err != nil || finder.calls != 1 {
		t.Fatalf("empty pass: calls=%d err=%v", finder.calls, err)
	}
}

// A reader that cannot tell leaves every record as it was.
func TestSettleOpenForSessionLeavesRecordsWhenTheReaderCannotTell(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_absorbed_blind")
	id, key := submittedWake(t, s, b)
	finder := &manyFinder{err: errors.New("unreadable"), byKey: map[string]turnlog.Finding{key: {Found: true, AbsorbedInto: "u-1", Terminal: &endedInHistory}}}
	if _, err := s.SettleOpenForSession(ctx, b.ID, b.NativeLocator, turnlog.Reconciliation{Finders: map[string]turnlog.Finder{b.AdapterID: finder}}); err != nil {
		t.Fatal(err)
	}
	if got := turnOf(t, s, id); got.State != turnlog.StateSubmitted || got.SteeredInto != "" {
		t.Fatalf("record = %+v", got)
	}
}

// C-3, direct case: a direct message the history shows only as absorbed gets steered_into and hands its kept text to the
// history, like a settled steer.
func TestAbsorbedDirectMessageSettlesLikeASteer(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_absorbed_direct")
	message := attempting(t, s, b, "kept text")
	finder := &fakeFinder{finding: turnlog.Finding{Found: true, AbsorbedInto: "u-direct", Terminal: &endedInHistory, Session: turnlog.SessionPresent}}
	if _, err := s.Reconcile(ctx, turnlog.Reconciliation{Finders: map[string]turnlog.Finder{b.AdapterID: finder}}); err != nil {
		t.Fatal(err)
	}
	got := turnOf(t, s, message.Turn.TurnID)
	if got.State != turnlog.StateEnded || got.SteeredInto != "u-direct" || got.Disposition != turnlog.Unmapped {
		t.Fatalf("direct record = %+v", got)
	}
	if kept, err := s.GetDirect(ctx, message.Turn.TurnID); err == nil && kept.Text != "" {
		t.Fatalf("the kept text was not handed over: %+v", kept)
	}
}
