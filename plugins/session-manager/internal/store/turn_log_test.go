package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

func wakeSubmission(b Binding, input string) turnlog.Submission {
	digest, size := turnlog.Digest("wake text " + input)
	return turnlog.Submission{BindingID: b.ID, NativeSessionID: b.NativeLocator, Trigger: turnlog.TriggerWake,
		NativeInputID: input, NativeKey: input, TextSHA256: digest, TextBytes: size}
}

func newInput(t *testing.T) string {
	t.Helper()
	id, err := turnlog.NewID("inp")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func turnOf(t *testing.T, s *Store, id string) turnlog.Turn {
	t.Helper()
	turn, err := s.GetTurn(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return turn
}

func countRows(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The turn log is metadata: no column of manager_turns can hold prompt or
// reply text, and the one table that holds text is the direct-message payload.
func TestTurnRecordHoldsNoTextColumn(t *testing.T) {
	s := testStore(t, testProjectID)
	rows, err := s.db.Query(`SELECT name,type FROM pragma_table_info('manager_turns')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			t.Fatal(err)
		}
		if name == "text" || name == "prompt" || name == "reply" || name == "content" {
			t.Fatalf("manager_turns has a text column %q", name)
		}
	}
}

func TestSubmissionFollowsTheStateMachineOnce(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_turn_machine")
	input := newInput(t)
	id, err := s.Submit(ctx, wakeSubmission(b, input))
	if err != nil {
		t.Fatal(err)
	}
	turn := turnOf(t, s, id)
	if turn.State != turnlog.StateSubmitted || turn.Trigger != turnlog.TriggerWake || turn.NativeInputID != input || turn.NativeSessionID != b.NativeLocator ||
		turn.MemberID != b.MemberID || turn.SubmittedAt == nil || turn.StartedAt != nil || turn.EndedAt != nil || len(turn.TextSHA256) != 64 {
		t.Fatalf("submitted = %+v", turn)
	}
	if again, err := s.Submit(ctx, wakeSubmission(b, input)); err != nil || again != id {
		t.Fatalf("same input = %q %v", again, err)
	}
	conflicting := wakeSubmission(b, input)
	conflicting.TextSHA256, _ = turnlog.Digest("different")
	if _, err := s.Submit(ctx, conflicting); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("same input, different text = %v", err)
	}
	if err := s.Uncertain(ctx, id, "native_outcome_unknown: receipt lost"); err != nil {
		t.Fatal(err)
	}
	if turn = turnOf(t, s, id); turn.State != turnlog.StateSubmitted || !strings.Contains(turn.Error, "receipt lost") {
		t.Fatalf("uncertain = %+v", turn)
	}
	started := time.Now().Add(-time.Second)
	if err := s.Admit(ctx, id, "native-turn-1", started); err != nil {
		t.Fatal(err)
	}
	if turn = turnOf(t, s, id); turn.NativeTurnID != "native-turn-1" || turn.StartedAt == nil || turn.State != turnlog.StateSubmitted {
		t.Fatalf("admitted = %+v", turn)
	}
	end := turnlog.Terminal{Disposition: turnlog.Failed, NativeTerminal: "failed/usageLimitExceeded", Error: "limit", At: time.Now()}
	if err := s.End(ctx, id, end); err != nil {
		t.Fatal(err)
	}
	turn = turnOf(t, s, id)
	if turn.State != turnlog.StateEnded || turn.Disposition != turnlog.Failed || turn.NativeTerminal != "failed/usageLimitExceeded" || turn.Error != "limit" || turn.EndedAt == nil {
		t.Fatalf("ended = %+v", turn)
	}
	// The first end wins; a second end and a later rejection change nothing.
	if err := s.End(ctx, id, turnlog.Terminal{Disposition: turnlog.Completed, NativeTerminal: "completed"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Reject(ctx, id, "native_busy"); !errors.Is(err, ErrPhase) {
		t.Fatalf("reject after end = %v", err)
	}
	if after := turnOf(t, s, id); after.Disposition != turnlog.Failed {
		t.Fatalf("second end changed the record: %+v", after)
	}
}

// A submission the harness definitely did not take is rejected with the code
// the manager got, and stays visible when the same input is sent again.
func TestRejectedSubmissionStaysVisibleWhenRetried(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_turn_reject")
	input := newInput(t)
	first, err := s.Submit(ctx, wakeSubmission(b, input))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Reject(ctx, first, "native_busy"); err != nil {
		t.Fatal(err)
	}
	if turn := turnOf(t, s, first); turn.State != turnlog.StateRejected || turn.RejectReason != "native_busy" {
		t.Fatalf("rejected = %+v", turn)
	}
	second, err := s.Submit(ctx, wakeSubmission(b, input))
	if err != nil || second == first {
		t.Fatalf("retry = %q %v (first %q)", second, err, first)
	}
	if turn := turnOf(t, s, first); turn.State != turnlog.StateRejected {
		t.Fatalf("the rejection was lost: %+v", turn)
	}
	page, err := s.ListTurns(ctx, b.ID, 0, 10)
	if err != nil || len(page) != 2 || page[0].TurnID != second || page[1].TurnID != first {
		t.Fatalf("page = %+v %v", page, err)
	}
}

func TestOnboardingIsKeyedByItsCorrelationAndHasNoInputID(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_turn_onboard")
	digest, size := turnlog.Digest("onboarding text")
	sub := turnlog.Submission{BindingID: b.ID, NativeSessionID: b.NativeLocator, Trigger: turnlog.TriggerOnboarding,
		OnboardingCorrelation: "teamup-onboarding:cmd_turn_onboard", NativeKey: "teamup-onboarding:cmd_turn_onboard", TextSHA256: digest, TextBytes: size}
	id, err := s.Submit(ctx, sub)
	if err != nil {
		t.Fatal(err)
	}
	if turn := turnOf(t, s, id); turn.NativeInputID != "" || turn.OnboardingCorrelation != sub.OnboardingCorrelation || turn.Trigger != turnlog.TriggerOnboarding {
		t.Fatalf("onboarding = %+v", turn)
	}
	if again, err := s.Submit(ctx, sub); err != nil || again != id {
		t.Fatalf("replay = %q %v", again, err)
	}
	bad := sub
	bad.NativeInputID = newInput(t)
	if _, err := s.Submit(ctx, bad); err == nil {
		t.Fatal("an onboarding submission with an input ID was accepted")
	}
}

// A control creates no turn. It acts on the worker's active turn only: the one
// running now and any submission that joined it. A queued record, a stale one
// whose delivery is uncertain and an ended one are not the active turn.
func TestControlsActOnTheActiveTurnOnly(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_turn_control")
	if err := s.Control(ctx, b.ID, turnlog.ControlStopTask, "requested"); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, s, `SELECT count(*) FROM manager_turns`); n != 0 {
		t.Fatalf("a control with no open turn created %d records", n)
	}
	submit := func() string {
		id, err := s.Submit(ctx, wakeSubmission(b, newInput(t)))
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	ended := submit()
	if err := s.End(ctx, ended, turnlog.Terminal{Disposition: turnlog.Completed, NativeTerminal: "completed"}); err != nil {
		t.Fatal(err)
	}
	stale := submit() // submitted long ago, the fault left it uncertain
	if err := s.Uncertain(ctx, stale, "native_outcome_unknown"); err != nil {
		t.Fatal(err)
	}
	queued := submit() // accepted, not started: waits behind the running turn
	if err := s.Admit(ctx, queued, "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	active := submit()
	if err := s.Admit(ctx, active, "native-active", time.Now()); err != nil {
		t.Fatal(err)
	}
	steered := submit() // joined the running native turn
	if err := s.Admit(ctx, steered, "native-active", time.Time{}); err != nil {
		t.Fatal(err)
	}
	other := managed(t, s, "cmd_turn_control_other")
	otherActive, _ := s.Submit(ctx, wakeSubmission(other, newInput(t)))
	if err := s.Admit(ctx, otherActive, "native-other", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.Control(ctx, b.ID, turnlog.ControlStopTask, "requested"); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]int{active: 1, steered: 1, queued: 0, stale: 0, ended: 0, otherActive: 0} {
		events := turnOf(t, s, id).ControlEvents
		if len(events) != want {
			t.Fatalf("%s has %d events, want %d: %+v", id, len(events), want, events)
		}
		if want == 1 && (events[0].Kind != "stop_task" || events[0].Result != "requested" || events[0].At.IsZero()) {
			t.Fatalf("event = %+v", events[0])
		}
	}
	// A named turn is exactly the one the caller acted on, if it is open.
	if err := s.ControlTurn(ctx, queued, turnlog.ControlCancel, "requested"); err != nil {
		t.Fatal(err)
	}
	if err := s.ControlTurn(ctx, ended, turnlog.ControlCancel, "requested"); err != nil {
		t.Fatal(err)
	}
	if len(turnOf(t, s, queued).ControlEvents) != 1 || len(turnOf(t, s, ended).ControlEvents) != 0 {
		t.Fatal("ControlTurn did not act on exactly the named open turn")
	}
}

// Copilot answers its own cancel with end_turn: the manager's recorded cancel
// is what makes that a cancellation, and its deadline cancel a timeout.
func TestEndAfterTheManagersOwnCancelIsCancelledOrTimedOut(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_turn_cancel")
	for kind, want := range map[string]turnlog.Disposition{turnlog.ControlCancel: turnlog.Cancelled, turnlog.ControlDeadlineCancel: turnlog.TimedOut} {
		id, _ := s.Submit(ctx, wakeSubmission(b, newInput(t)))
		if err := s.ControlTurn(ctx, id, kind, "requested"); err != nil {
			t.Fatal(err)
		}
		if err := s.End(ctx, id, turnlog.Terminal{Disposition: turnlog.Completed, NativeTerminal: "end_turn"}); err != nil {
			t.Fatal(err)
		}
		if turn := turnOf(t, s, id); turn.Disposition != want || turn.NativeTerminal != "end_turn" {
			t.Fatalf("%s: %+v", kind, turn)
		}
	}
}

func TestRetentionPrunesOnlyOldFinishedRecords(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	s.SetTurnLogRetention(3)
	b := managed(t, s, "cmd_turn_retention")
	openTurn, _ := s.Submit(ctx, wakeSubmission(b, newInput(t)))
	uncertain, _ := s.Submit(ctx, wakeSubmission(b, newInput(t)))
	if err := s.Uncertain(ctx, uncertain, "native_outcome_unknown"); err != nil {
		t.Fatal(err)
	}
	pending, err := s.EnqueueDirect(ctx, DirectRequest{BindingID: b.ID, AuthorMemberID: "mem_author", Text: "wait for me"})
	if err != nil {
		t.Fatal(err)
	}
	var finished []string
	for i := 0; i < 8; i++ {
		id, _ := s.Submit(ctx, wakeSubmission(b, newInput(t)))
		kind := turnlog.Completed
		if i%2 == 1 {
			kind = turnlog.Failed
		}
		if err := s.End(ctx, id, turnlog.Terminal{Disposition: kind, NativeTerminal: "x"}); err != nil {
			t.Fatal(err)
		}
		finished = append(finished, id)
	}
	for _, id := range []string{openTurn, uncertain, pending.Turn.TurnID} {
		if _, err := s.GetTurn(ctx, id); err != nil {
			t.Fatalf("open record %s was pruned: %v", id, err)
		}
	}
	for i, id := range finished {
		_, err := s.GetTurn(ctx, id)
		kept := i >= len(finished)-3
		if kept && err != nil {
			t.Fatalf("recent finished record %d pruned: %v", i, err)
		}
		if !kept && !errors.Is(err, ErrNotFound) {
			t.Fatalf("old finished record %d kept: %v", i, err)
		}
	}
	// Another worker's records are untouched by this worker's pruning.
	other := managed(t, s, "cmd_turn_retention_other")
	id, _ := s.Submit(ctx, wakeSubmission(other, newInput(t)))
	_ = s.End(ctx, id, turnlog.Terminal{Disposition: turnlog.Completed, NativeTerminal: "x"})
	if _, err := s.GetTurn(ctx, id); err != nil {
		t.Fatal(err)
	}
}

func TestDirectMessageQueueIsFIFOAndCancellable(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_direct_queue")
	first, err := s.EnqueueDirect(ctx, DirectRequest{BindingID: b.ID, AuthorMemberID: "mem_author", Text: "first"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.EnqueueDirect(ctx, DirectRequest{BindingID: b.ID, AuthorMemberID: "mem_author", Text: "second"})
	if err != nil {
		t.Fatal(err)
	}
	if first.Turn.State != turnlog.StatePending || first.AttemptState != turnlog.AttemptQueued || first.Turn.Trigger != turnlog.TriggerDirect ||
		!turnlog.ValidID("chat", first.Turn.DirectMessageID) || !turnlog.ValidID("inp", first.Turn.NativeInputID) || !turnlog.ValidID("trn", first.Turn.TurnID) ||
		first.Turn.NativeSessionID != b.NativeLocator || first.Turn.AuthorMemberID != "mem_author" {
		t.Fatalf("first = %+v", first)
	}
	if wantDigest, wantSize := turnlog.Digest("first"); first.Turn.TextSHA256 != wantDigest || first.Turn.TextBytes != wantSize {
		t.Fatalf("digest = %+v", first.Turn)
	}
	next, found, err := s.NextDirect(ctx, b.ID)
	if err != nil || !found || next.Turn.TurnID != first.Turn.TurnID || next.Text != "first" {
		t.Fatalf("next = %+v %v %v", next, found, err)
	}
	// The queue is FIFO: the second cannot be submitted before the first.
	if _, err := s.BeginDirectAttempt(ctx, second.Turn.TurnID, b.NativeLocator, "key", digest("x"), 1); !errors.Is(err, ErrDirectOrder) {
		t.Fatalf("out of order attempt = %v", err)
	}
	// Only the author or an operator may cancel; the cancel keeps the record.
	if err := s.CancelDirect(ctx, first.Turn.TurnID, "mem_stranger", false); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("stranger cancel = %v", err)
	}
	if err := s.CancelDirect(ctx, first.Turn.TurnID, "mem_author", false); err != nil {
		t.Fatal(err)
	}
	cancelled := turnOf(t, s, first.Turn.TurnID)
	if cancelled.State != turnlog.StateCancelledBeforeSubmit || cancelled.RejectReason != turnlog.ReasonCancelled {
		t.Fatalf("cancelled = %+v", cancelled)
	}
	if n := countRows(t, s, `SELECT count(*) FROM manager_direct_messages WHERE turn_id=?`, first.Turn.TurnID); n != 0 {
		t.Fatal("a cancelled message kept its payload")
	}
	if err := s.CancelDirect(ctx, first.Turn.TurnID, "mem_author", false); err != nil {
		t.Fatalf("repeat cancel = %v", err)
	}
	if next, found, _ = s.NextDirect(ctx, b.ID); !found || next.Turn.TurnID != second.Turn.TurnID {
		t.Fatalf("after cancel next = %+v %v", next, found)
	}
	// An operator may cancel; a submitted message cannot be cancelled.
	attempt, err := s.BeginDirectAttempt(ctx, second.Turn.TurnID, b.NativeLocator, "key-2", digest("submitted"), 9)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CancelDirect(ctx, second.Turn.TurnID, "", true); !errors.Is(err, ErrDirectNotCancellable) {
		t.Fatalf("cancel after submit = %v", err)
	}
	if attempt.AttemptState != turnlog.AttemptAttempting || attempt.AttemptedAt == nil || attempt.Turn.State != turnlog.StateSubmitted || attempt.Turn.NativeKey != "key-2" || attempt.Turn.TextBytes != 9 {
		t.Fatalf("attempt = %+v", attempt)
	}
	for _, bad := range []DirectRequest{
		{BindingID: b.ID, AuthorMemberID: "mem_author", Text: ""},
		{BindingID: b.ID, AuthorMemberID: "mem_author", Text: "nul\x00"},
		{BindingID: b.ID, AuthorMemberID: "mem_author", Text: strings.Repeat("x", 11), MaxBytes: 10},
		{BindingID: b.ID, AuthorMemberID: "", Text: "x"},
	} {
		if _, err := s.EnqueueDirect(ctx, bad); err == nil {
			t.Fatalf("invalid direct message accepted: %+v", bad)
		}
	}
}

// A definite busy answer returns a message to pending in its place; admission
// keeps custody until first correlation, while a rejection deletes it.
func TestDirectPayloadLivesUntilCorrelationOrRejection(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_direct_payload")
	enqueue := func(text string) DirectMessage {
		message, err := s.EnqueueDirect(ctx, DirectRequest{BindingID: b.ID, AuthorMemberID: "mem_author", Text: text})
		if err != nil {
			t.Fatal(err)
		}
		return message
	}
	payloads := func() int { return countRows(t, s, `SELECT count(*) FROM manager_direct_messages`) }

	busy := enqueue("busy then admitted")
	if _, err := s.BeginDirectAttempt(ctx, busy.Turn.TurnID, b.NativeLocator, busy.Turn.NativeInputID, digest("h"), 1); err != nil {
		t.Fatal(err)
	}
	if err := s.DeferDirect(ctx, busy.Turn.TurnID); err != nil {
		t.Fatal(err)
	}
	back := turnOf(t, s, busy.Turn.TurnID)
	if back.State != turnlog.StatePending || back.SubmittedAt != nil || payloads() != 1 {
		t.Fatalf("after busy = %+v payloads=%d", back, payloads())
	}
	next, found, _ := s.NextDirect(ctx, b.ID)
	if !found || next.Turn.TurnID != busy.Turn.TurnID || next.AttemptState != turnlog.AttemptQueued {
		t.Fatalf("a busy message lost its place: %+v", next)
	}
	if _, err := s.BeginDirectAttempt(ctx, busy.Turn.TurnID, b.NativeLocator, busy.Turn.NativeInputID, digest("h"), 1); err != nil {
		t.Fatal(err)
	}
	if err := s.Admit(ctx, busy.Turn.TurnID, "native-turn", time.Now()); err != nil {
		t.Fatal(err)
	}
	if payloads() != 1 || turnOf(t, s, busy.Turn.TurnID).State != turnlog.StateSubmitted {
		t.Fatalf("admission lost the payload: %d", payloads())
	}
	if err := s.CorrelateDirect(ctx, busy.Turn.TurnID); err != nil {
		t.Fatal(err)
	}
	if payloads() != 0 {
		t.Fatalf("correlation kept the payload: %d", payloads())
	}

	refused := enqueue("rejected")
	if _, err := s.BeginDirectAttempt(ctx, refused.Turn.TurnID, b.NativeLocator, refused.Turn.NativeInputID, digest("h"), 1); err != nil {
		t.Fatal(err)
	}
	if err := s.Reject(ctx, refused.Turn.TurnID, "native_not_executed"); err != nil {
		t.Fatal(err)
	}
	if payloads() != 0 || turnOf(t, s, refused.Turn.TurnID).State != turnlog.StateRejected {
		t.Fatal("a rejected message kept its payload")
	}

	// An uncertain submit keeps the payload through any number of faults.
	unsure := enqueue("uncertain")
	if _, err := s.BeginDirectAttempt(ctx, unsure.Turn.TurnID, b.NativeLocator, unsure.Turn.NativeInputID, digest("h"), 1); err != nil {
		t.Fatal(err)
	}
	if err := s.Uncertain(ctx, unsure.Turn.TurnID, "transport fault"); err != nil {
		t.Fatal(err)
	}
	if payloads() != 1 {
		t.Fatal("an uncertain submit lost its payload")
	}
}

// reopen simulates a manager restart: a fresh Store over the same database.
func reopen(t *testing.T, s *Store) *Store {
	t.Helper()
	var path string
	if err := s.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	project := s.projectID
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	opened, err := Open(context.Background(), path, project)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { opened.Close() })
	return opened
}

func setAdapter(t *testing.T, s *Store, bindingID, adapter string) {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE bindings SET adapter_id=? WHERE id=?`, adapter, bindingID); err != nil {
		t.Fatal(err)
	}
}

type fakeFinder struct {
	finding turnlog.Finding
	err     error
	asked   int
}

func (f *fakeFinder) Find(context.Context, turnlog.Turn) (turnlog.Finding, error) {
	f.asked++
	return f.finding, f.err
}

type fakeResender struct {
	outcome turnlog.ResendOutcome
	sent    []string
	inputs  []string
}

func (f *fakeResender) Resend(_ context.Context, turn turnlog.Turn, text string) (turnlog.ResendOutcome, string, string, error) {
	f.sent = append(f.sent, text)
	f.inputs = append(f.inputs, turn.NativeInputID)
	return f.outcome, "native-turn-resent", "", nil
}

func attempting(t *testing.T, s *Store, b Binding, text string) DirectMessage {
	t.Helper()
	message, err := s.EnqueueDirect(context.Background(), DirectRequest{BindingID: b.ID, AuthorMemberID: "mem_author", Text: text})
	if err != nil {
		t.Fatal(err)
	}
	message, err = s.BeginDirectAttempt(context.Background(), message.Turn.TurnID, b.NativeLocator, message.Turn.NativeInputID, message.Turn.TextSHA256, message.Turn.TextBytes)
	if err != nil {
		t.Fatal(err)
	}
	return message
}

// Crash point 1: the manager died after committing `attempting` and before or
// during the native call. The row is reconciled before anything is sent: only
// OpenCode, whose duplicate ID is proven idempotent, sends again, with the
// same ID; every other harness keeps the payload and offers Send again.
func TestCrashBeforeTheNativeCallReconcilesFirstAndSendsAgainOnlyForOpenCode(t *testing.T) {
	for _, tc := range []struct {
		name, adapter string
		resends       bool
	}{
		{"codex", "codex-app-server", false},
		{"claude", "claude-stream-json", false},
		{"copilot", "copilot-acp", false},
		{"opencode", "opencode-service", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := testStore(t, testProjectID)
			b := managed(t, s, "cmd_crash_one_"+tc.name)
			setAdapter(t, s, b.ID, tc.adapter)
			message := attempting(t, s, b, "do the thing")
			// The restart: a fresh Store over the same database.
			s = reopen(t, s)
			finder, resender := &fakeFinder{finding: turnlog.Finding{Session: turnlog.SessionPresent}}, &fakeResender{outcome: turnlog.ResendAdmitted}
			// Every adapter is given a resender; only OpenCode may use it.
			readers := turnlog.Reconciliation{Finders: map[string]turnlog.Finder{tc.adapter: finder}, Resenders: map[string]turnlog.Resender{tc.adapter: resender}}
			report, err := s.Reconcile(ctx, readers)
			if err != nil {
				t.Fatal(err)
			}
			if finder.asked == 0 {
				t.Fatal("the payload was not reconciled by key before any resend")
			}
			turn := turnOf(t, s, message.Turn.TurnID)
			payloads := countRows(t, s, `SELECT count(*) FROM manager_direct_messages WHERE turn_id=?`, message.Turn.TurnID)
			if tc.resends {
				if len(resender.sent) != 1 || resender.sent[0] != "do the thing" || resender.inputs[0] != message.Turn.NativeInputID || report.Resent != 1 {
					t.Fatalf("resend = %+v report=%+v", resender, report)
				}
				if payloads != 1 || turn.State != turnlog.StateSubmitted || turn.NativeTurnID != "native-turn-resent" {
					t.Fatalf("after resend: %+v payloads=%d", turn, payloads)
				}
				return
			}
			if len(resender.sent) != 0 {
				t.Fatalf("%s sent a payload again automatically", tc.name)
			}
			var state string
			if err := s.db.QueryRow(`SELECT attempt_state FROM manager_direct_messages WHERE turn_id=?`, message.Turn.TurnID).Scan(&state); err != nil {
				t.Fatal(err)
			}
			if payloads != 1 || state != turnlog.AttemptUncertain || turn.State != turnlog.StateSubmitted || turn.Error != turnlog.DeliveryUncertain || report.Uncertain != 1 {
				t.Fatalf("after reconcile: %+v payloads=%d state=%s report=%+v", turn, payloads, state, report)
			}
			// Send again: a new message with new IDs from the kept text; the
			// old payload goes and the old turn stays, still being watched.
			fresh, err := s.ResendDirect(ctx, message.Turn.TurnID, "mem_author", false)
			if err != nil {
				t.Fatal(err)
			}
			if fresh.Text != "do the thing" || fresh.Turn.DirectMessageID == message.Turn.DirectMessageID || fresh.Turn.NativeInputID == message.Turn.NativeInputID || fresh.Turn.State != turnlog.StatePending {
				t.Fatalf("send again = %+v", fresh)
			}
			if n := countRows(t, s, `SELECT count(*) FROM manager_direct_messages WHERE turn_id=?`, message.Turn.TurnID); n != 0 {
				t.Fatal("send again kept the old payload")
			}
			if old := turnOf(t, s, message.Turn.TurnID); old.State != turnlog.StateSubmitted {
				t.Fatalf("the old turn stopped being watched: %+v", old)
			}
		})
	}
}

// Discard deletes the kept text without ending the turn.
func TestDiscardDeletesTheKeptTextOfAnUncertainMessage(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_discard")
	message := attempting(t, s, b, "text")
	if err := s.DiscardDirect(ctx, message.Turn.TurnID, "mem_author", false); !errors.Is(err, ErrPhase) {
		t.Fatalf("discard before it is uncertain = %v", err)
	}
	notThere := &fakeFinder{finding: turnlog.Finding{Session: turnlog.SessionPresent}}
	if _, err := s.Reconcile(ctx, turnlog.Reconciliation{Finders: map[string]turnlog.Finder{"codex-app-server": notThere}}); err != nil {
		t.Fatal(err)
	}
	if err := s.DiscardDirect(ctx, message.Turn.TurnID, "mem_stranger", false); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("stranger discard = %v", err)
	}
	if err := s.DiscardDirect(ctx, message.Turn.TurnID, "mem_author", false); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, s, `SELECT count(*) FROM manager_direct_messages`); n != 0 {
		t.Fatal("discard kept the text")
	}
	if turn := turnOf(t, s, message.Turn.TurnID); turn.State != turnlog.StateSubmitted {
		t.Fatalf("discard ended the turn: %+v", turn)
	}
}

// Crash point 2: the harness took the message and the manager died before it
// finalized. The reader finds the key: the turn is settled, the payload goes,
// and nothing is sent a second time, even for OpenCode.
func TestCrashAfterAnAcceptedCallSettlesByKeyWithoutASecondSend(t *testing.T) {
	for _, adapter := range []string{"codex-app-server", "claude-stream-json", "copilot-acp", "opencode-service"} {
		t.Run(adapter, func(t *testing.T) {
			ctx := context.Background()
			s := testStore(t, testProjectID)
			b := managed(t, s, "cmd_crash_two_"+adapter)
			setAdapter(t, s, b.ID, adapter)
			message := attempting(t, s, b, "accepted")
			s = reopen(t, s)
			ended := &turnlog.Terminal{Disposition: turnlog.Completed, NativeTerminal: "completed", At: time.Now()}
			finder := &fakeFinder{finding: turnlog.Finding{Found: true, NativeTurnID: "native-found", Terminal: ended, Session: turnlog.SessionPresent}}
			resender := &fakeResender{outcome: turnlog.ResendAdmitted}
			report, err := s.Reconcile(ctx, turnlog.Reconciliation{
				Finders: map[string]turnlog.Finder{adapter: finder}, Resenders: map[string]turnlog.Resender{adapter: resender}})
			if err != nil {
				t.Fatal(err)
			}
			turn := turnOf(t, s, message.Turn.TurnID)
			if len(resender.sent) != 0 || report.Settled != 1 || turn.State != turnlog.StateEnded || turn.Disposition != turnlog.Completed || turn.NativeTurnID != "native-found" {
				t.Fatalf("settled = %+v report=%+v sent=%v", turn, report, resender.sent)
			}
			if n := countRows(t, s, `SELECT count(*) FROM manager_direct_messages`); n != 0 {
				t.Fatal("a settled message kept its payload")
			}
		})
	}
}

// Found while still running: submitted with the native turn recorded.
func TestFoundButRunningStaysSubmittedAndDropsThePayload(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_found_running")
	message := attempting(t, s, b, "running")
	finder := &fakeFinder{finding: turnlog.Finding{Found: true, NativeTurnID: "native-run", Session: turnlog.SessionPresent}}
	if _, err := s.Reconcile(ctx, turnlog.Reconciliation{Finders: map[string]turnlog.Finder{"codex-app-server": finder}}); err != nil {
		t.Fatal(err)
	}
	turn := turnOf(t, s, message.Turn.TurnID)
	if turn.State != turnlog.StateSubmitted || turn.NativeTurnID != "native-run" || countRows(t, s, `SELECT count(*) FROM manager_direct_messages`) != 0 {
		t.Fatalf("running = %+v", turn)
	}
}

// After a restart an uncertain submit settles by its key, and a native
// session that is gone or replaced with the key absent is a lost connection.
func TestRestartSettlesSubmittedTurnsByKeyOrLostConnection(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_restart_submitted")
	found, _ := s.Submit(ctx, wakeSubmission(b, newInput(t)))
	lost, _ := s.Submit(ctx, wakeSubmission(b, newInput(t)))
	replaced, _ := s.Submit(ctx, wakeSubmission(b, newInput(t)))
	unknown, _ := s.Submit(ctx, wakeSubmission(b, newInput(t)))
	present, _ := s.Submit(ctx, wakeSubmission(b, newInput(t)))
	keys := map[string]turnlog.Finding{
		turnOf(t, s, found).NativeKey:    {Found: true, NativeTurnID: "t1", Terminal: &turnlog.Terminal{Disposition: turnlog.Failed, NativeTerminal: "failed"}, Session: turnlog.SessionPresent},
		turnOf(t, s, lost).NativeKey:     {Session: turnlog.SessionGone},
		turnOf(t, s, replaced).NativeKey: {Session: turnlog.SessionReplaced},
		turnOf(t, s, present).NativeKey:  {Session: turnlog.SessionPresent},
	}
	s = reopen(t, s)
	readers := turnlog.Reconciliation{Finders: map[string]turnlog.Finder{"codex-app-server": keyedFinder{keys: keys, unknown: turnOf(t, s, unknown).NativeKey}}}
	report, err := s.Reconcile(ctx, readers)
	if err != nil {
		t.Fatal(err)
	}
	if turn := turnOf(t, s, found); turn.State != turnlog.StateEnded || turn.Disposition != turnlog.Failed {
		t.Fatalf("found = %+v", turn)
	}
	for _, id := range []string{lost, replaced} {
		if turn := turnOf(t, s, id); turn.State != turnlog.StateEnded || turn.Disposition != turnlog.ConnectionLost {
			t.Fatalf("%s = %+v", id, turn)
		}
	}
	for _, id := range []string{unknown, present} {
		if turn := turnOf(t, s, id); turn.State != turnlog.StateSubmitted {
			t.Fatalf("%s should stay submitted: %+v", id, turn)
		}
	}
	if report.Settled != 1 || report.Ended != 2 {
		t.Fatalf("report = %+v", report)
	}
}

type keyedFinder struct {
	keys    map[string]turnlog.Finding
	unknown string
}

func (f keyedFinder) Find(_ context.Context, turn turnlog.Turn) (turnlog.Finding, error) {
	if turn.NativeKey == f.unknown {
		return turnlog.Finding{}, errors.New("history unavailable")
	}
	return f.keys[turn.NativeKey], nil
}

// A restart reloads waiting messages in created order, and a waiting message
// of a worker being removed ends as cancelled_before_submit(worker_removed).
func TestRestartKeepsPendingFIFOAndCancelsThoseOfRemovedWorkers(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_restart_pending")
	gone := managed(t, s, "cmd_restart_removed")
	var order []string
	for i := 0; i < 3; i++ {
		message, err := s.EnqueueDirect(ctx, DirectRequest{BindingID: b.ID, AuthorMemberID: "mem_author", Text: fmt.Sprintf("m%d", i)})
		if err != nil {
			t.Fatal(err)
		}
		order = append(order, message.Turn.TurnID)
	}
	orphan, err := s.EnqueueDirect(ctx, DirectRequest{BindingID: gone.ID, AuthorMemberID: "mem_author", Text: "never sent"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE bindings SET binding_state='removing' WHERE id=?`, gone.ID); err != nil {
		t.Fatal(err)
	}
	s = reopen(t, s)
	report, err := s.Reconcile(ctx, turnlog.Reconciliation{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range order {
		next, found, err := s.NextDirect(ctx, b.ID)
		if err != nil || !found || next.Turn.TurnID != want {
			t.Fatalf("FIFO broken: want %s got %+v %v", want, next, err)
		}
		if err := s.CancelDirect(ctx, want, "mem_author", false); err != nil {
			t.Fatal(err)
		}
	}
	cancelled := turnOf(t, s, orphan.Turn.TurnID)
	if cancelled.State != turnlog.StateCancelledBeforeSubmit || cancelled.RejectReason != turnlog.ReasonWorkerRemoved || report.Cancelled != 1 {
		t.Fatalf("removed worker's message = %+v report=%+v", cancelled, report)
	}
	if n := countRows(t, s, `SELECT count(*) FROM manager_direct_messages WHERE binding_id=?`, gone.ID); n != 0 {
		t.Fatal("a removed worker's payload was kept")
	}
}

// Removal fences the worker and cancels what waits; finishing it deletes the
// worker's records.
func TestRemovalCancelsWaitingMessagesThenDeletesTheRecords(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_remove_turns")
	waiting, err := s.EnqueueDirect(ctx, DirectRequest{BindingID: b.ID, AuthorMemberID: "mem_author", Text: "waiting"})
	if err != nil {
		t.Fatal(err)
	}
	kept, _ := s.Submit(ctx, wakeSubmission(b, newInput(t)))
	if _, _, err := s.AdmitRemoval(ctx, "ctl_remove_turns", b.ID, "dismissal", keepOptions, nil); err != nil {
		t.Fatal(err)
	}
	if turn := turnOf(t, s, waiting.Turn.TurnID); turn.State != turnlog.StateCancelledBeforeSubmit || turn.RejectReason != turnlog.ReasonWorkerRemoved {
		t.Fatalf("at the fence = %+v", turn)
	}
	if _, err := s.GetTurn(ctx, kept); err != nil {
		t.Fatal("the fence deleted a record early")
	}
	if _, err := s.EnqueueDirect(ctx, DirectRequest{BindingID: b.ID, AuthorMemberID: "mem_author", Text: "late"}); !errors.Is(err, ErrWorkerRemoving) {
		t.Fatalf("enqueue on a removing worker = %v", err)
	}
	if _, err := s.Submit(ctx, wakeSubmission(b, newInput(t))); !errors.Is(err, ErrWorkerRemoving) {
		t.Fatalf("submit on a removing worker = %v", err)
	}
	if err := s.MarkControlCoreRetired(ctx, "ctl_remove_turns"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishRemoval(ctx, "ctl_remove_turns", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, s, `SELECT count(*) FROM manager_turns WHERE binding_id=?`, b.ID); n != 0 {
		t.Fatalf("a removed worker kept %d turn records", n)
	}
}

func TestOpenCodeRunEndsEveryQueuedInputAndStartsTheOldest(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_opencode_run")
	setAdapter(t, s, b.ID, "opencode-service")
	var ids []string
	for i := 0; i < 2; i++ {
		digest, size := turnlog.Digest(fmt.Sprintf("Teamup: %d unread", i+1))
		id, err := s.Submit(ctx, turnlog.Submission{BindingID: b.ID, NativeSessionID: b.NativeLocator, Trigger: turnlog.TriggerWake,
			NativeKey: fmt.Sprintf("msg_inbox%d", i), TextSHA256: digest, TextBytes: size})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := s.StartOpenForSession(ctx, b.ID, b.NativeLocator, time.Now()); err != nil {
		t.Fatal(err)
	}
	if turnOf(t, s, ids[0]).StartedAt == nil || turnOf(t, s, ids[1]).StartedAt != nil {
		t.Fatal("the run did not start exactly the oldest open turn")
	}
	n, err := s.EndOpenForSession(ctx, b.ID, b.NativeLocator, turnlog.Terminal{Disposition: turnlog.Cancelled, NativeTerminal: "interrupted/user"})
	if err != nil || n != 2 {
		t.Fatalf("ended %d: %v", n, err)
	}
	for _, id := range ids {
		if turn := turnOf(t, s, id); turn.State != turnlog.StateEnded || turn.Disposition != turnlog.Cancelled {
			t.Fatalf("%+v", turn)
		}
	}
}

func TestListTurnsPagesNewestFirst(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_page_turns")
	var ids []string
	for i := 0; i < 5; i++ {
		id, _ := s.Submit(ctx, wakeSubmission(b, newInput(t)))
		ids = append(ids, id)
	}
	first, err := s.ListTurns(ctx, b.ID, 0, 2)
	if err != nil || len(first) != 2 || first[0].TurnID != ids[4] || first[1].TurnID != ids[3] {
		t.Fatalf("first page = %+v %v", first, err)
	}
	second, err := s.ListTurns(ctx, b.ID, first[1].Seq, 2)
	if err != nil || len(second) != 2 || second[0].TurnID != ids[2] || second[1].TurnID != ids[1] {
		t.Fatalf("second page = %+v %v", second, err)
	}
}

func TestTurnIDsAreCanonical(t *testing.T) {
	for i := 0; i < 200; i++ {
		for _, prefix := range []string{"trn", "chat", "inp"} {
			id, err := turnlog.NewID(prefix)
			if err != nil || !turnlog.ValidID(prefix, id) {
				t.Fatalf("%s %q %v", prefix, id, err)
			}
		}
	}
	if turnlog.ValidID("inp", "inp_00000000000000000000000001") {
		t.Fatal("a non-canonical padding was accepted")
	}
}

// Cannot tell is not "not there": with no reader for the adapter, or a reader
// that fails, an attempting message stays attempting with its payload, and
// nothing is sent. Only a reader that looked and did not find the key lets the
// message become uncertain (or, for OpenCode, be sent again).
func TestMissingOrFailingReaderLeavesAnAttemptingMessageUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name, adapter string
		readers       func(adapter string, resender *fakeResender) turnlog.Reconciliation
	}{
		{"no reader", "codex-app-server", func(string, *fakeResender) turnlog.Reconciliation { return turnlog.Reconciliation{} }},
		{"no reader for opencode with a resender", "opencode-service", func(a string, r *fakeResender) turnlog.Reconciliation {
			return turnlog.Reconciliation{Resenders: map[string]turnlog.Resender{a: r}}
		}},
		{"reader error", "codex-app-server", func(a string, _ *fakeResender) turnlog.Reconciliation {
			return turnlog.Reconciliation{Finders: map[string]turnlog.Finder{a: &fakeFinder{err: errors.New("history unavailable")}}}
		}},
		{"reader error for opencode with a resender", "opencode-service", func(a string, r *fakeResender) turnlog.Reconciliation {
			return turnlog.Reconciliation{Finders: map[string]turnlog.Finder{a: &fakeFinder{err: errors.New("history unavailable")}}, Resenders: map[string]turnlog.Resender{a: r}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := testStore(t, testProjectID)
			b := managed(t, s, "cmd_unchanged_"+strings.ReplaceAll(tc.name, " ", "_"))
			setAdapter(t, s, b.ID, tc.adapter)
			message := attempting(t, s, b, "keep me")
			resender := &fakeResender{outcome: turnlog.ResendAdmitted}
			report, err := s.Reconcile(ctx, tc.readers(tc.adapter, resender))
			if err != nil {
				t.Fatal(err)
			}
			after, err := s.GetDirect(ctx, message.Turn.TurnID)
			if err != nil || after.AttemptState != turnlog.AttemptAttempting || after.Text != "keep me" || after.Turn.Error != "" || after.Turn.State != turnlog.StateSubmitted ||
				len(resender.sent) != 0 || report.Uncertain != 0 || report.Resent != 0 {
				t.Fatalf("after = %+v report=%+v sent=%v err=%v", after, report, resender.sent, err)
			}
			// A later pass with a reader that looked and found nothing decides.
			later := &fakeFinder{finding: turnlog.Finding{Session: turnlog.SessionPresent}}
			if _, err := s.Reconcile(ctx, turnlog.Reconciliation{Finders: map[string]turnlog.Finder{tc.adapter: later}}); err != nil {
				t.Fatal(err)
			}
			if again, _ := s.GetDirect(ctx, message.Turn.TurnID); again.AttemptState != turnlog.AttemptUncertain {
				t.Fatalf("the later definite answer did not apply: %+v", again)
			}
		})
	}
}

// A turn the manager saw start is the active turn, with no claim that the
// harness admitted it: it leaves a kept direct payload and a recorded fault
// alone.
func TestStartedMakesATurnActiveWithoutAdmittingIt(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_turn_started")
	id, _ := s.Submit(ctx, wakeSubmission(b, newInput(t)))
	if err := s.Control(ctx, b.ID, turnlog.ControlStopTask, "requested"); err != nil {
		t.Fatal(err)
	}
	if len(turnOf(t, s, id).ControlEvents) != 0 {
		t.Fatal("a turn nobody saw start received a control")
	}
	if err := s.Started(ctx, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.Control(ctx, b.ID, turnlog.ControlStopTask, "requested"); err != nil {
		t.Fatal(err)
	}
	turn := turnOf(t, s, id)
	if len(turn.ControlEvents) != 1 || turn.StartedAt == nil || turn.NativeTurnID != "" {
		t.Fatalf("started turn = %+v", turn)
	}
	// A direct message keeps its payload and its fault through Started.
	message := attempting(t, s, b, "kept")
	if err := s.Uncertain(ctx, message.Turn.TurnID, "transport fault"); err != nil {
		t.Fatal(err)
	}
	if err := s.Started(ctx, message.Turn.TurnID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if countRows(t, s, `SELECT count(*) FROM manager_direct_messages WHERE turn_id=?`, message.Turn.TurnID) != 1 || turnOf(t, s, message.Turn.TurnID).Error == "" {
		t.Fatal("Started deleted the payload or cleared the fault")
	}
}

// The merged view finds a native turn's records by any key the history
// carries, and the records the harness never took by sequence.
func TestTurnsByKeysAndLogOnlyCandidates(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_view_queries")
	other := managed(t, s, "cmd_view_queries_other")
	wake1, _ := s.Submit(ctx, wakeSubmission(b, newInput(t)))
	if err := s.Admit(ctx, wake1, "native-1", time.Now()); err != nil {
		t.Fatal(err)
	}
	rejected, _ := s.Submit(ctx, wakeSubmission(b, newInput(t)))
	if err := s.Reject(ctx, rejected, "native_busy"); err != nil {
		t.Fatal(err)
	}
	direct := attempting(t, s, b, "kept text")
	pending, err := s.EnqueueDirect(ctx, DirectRequest{BindingID: b.ID, AuthorMemberID: "mem_author", Text: "waiting"})
	if err != nil {
		t.Fatal(err)
	}
	otherTurn, _ := s.Submit(ctx, wakeSubmission(other, newInput(t)))
	first := turnOf(t, s, wake1)
	for _, key := range []string{first.NativeKey, first.NativeInputID, "native-1", direct.Turn.DirectMessageID} {
		got, err := s.TurnsByKeys(ctx, b.ID, []string{key})
		if err != nil || len(got) != 1 {
			t.Fatalf("key %q: %+v %v", key, got, err)
		}
	}
	got, err := s.TurnsByKeys(ctx, b.ID, []string{first.NativeKey, direct.Turn.DirectMessageID, "unknown"})
	if err != nil || len(got) != 2 || got[0].Seq < got[1].Seq {
		t.Fatalf("by keys = %+v %v", got, err)
	}
	if got, _ := s.TurnsByKeys(ctx, b.ID, []string{turnOf(t, s, otherTurn).NativeKey}); len(got) != 0 {
		t.Fatal("a key reached another worker's record")
	}
	if got, err := s.TurnsByKeys(ctx, b.ID, nil); err != nil || len(got) != 0 {
		t.Fatalf("no keys = %+v %v", got, err)
	}
	// A record that names its native turn is not a log-only candidate; the
	// rejected, the waiting and the unnamed ones are, newest first.
	candidates, err := s.LogOnlyCandidates(ctx, b.ID, 0, 0, 10)
	if err != nil || len(candidates) != 3 || candidates[0].TurnID != pending.Turn.TurnID || candidates[1].TurnID != direct.Turn.TurnID || candidates[2].TurnID != rejected {
		t.Fatalf("candidates = %+v %v", candidates, err)
	}
	between, err := s.LogOnlyCandidates(ctx, b.ID, turnOf(t, s, rejected).Seq, pending.Turn.Seq, 10)
	if err != nil || len(between) != 1 || between[0].TurnID != direct.Turn.TurnID {
		t.Fatalf("between = %+v %v", between, err)
	}
	states, err := s.AttemptStates(ctx, []string{direct.Turn.TurnID, pending.Turn.TurnID, wake1})
	if err != nil || states[direct.Turn.TurnID] != "attempting" || states[pending.Turn.TurnID] != "queued" || len(states) != 2 {
		t.Fatalf("states = %v %v", states, err)
	}
}

// An onboarding record is looked up by the correlation it was submitted with
// even when it carries no separate native key.
func TestReconcileLooksUpAnOnboardingByItsCorrelation(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_onboarding_lookup")
	digest, size := turnlog.Digest("onboarding")
	id, err := s.Submit(ctx, turnlog.Submission{BindingID: b.ID, NativeSessionID: b.NativeLocator, Trigger: turnlog.TriggerOnboarding,
		OnboardingCorrelation: "teamup-copilot-onboarding:cmd_x", TextSHA256: digest, TextBytes: size})
	if err != nil {
		t.Fatal(err)
	}
	if turnOf(t, s, id).NativeKey != "" {
		t.Fatal("the fixture was meant to have no native key")
	}
	finder := &fakeFinder{finding: turnlog.Finding{Found: true, NativeTurnID: "native-onboarding", Terminal: &turnlog.Terminal{Disposition: turnlog.Unmapped, NativeTerminal: "ended_in_history"}}}
	report, err := s.Reconcile(ctx, turnlog.Reconciliation{Finders: map[string]turnlog.Finder{"codex-app-server": finder}})
	if err != nil || finder.asked != 1 || report.Settled != 1 {
		t.Fatalf("asked=%d report=%+v %v", finder.asked, report, err)
	}
	if turn := turnOf(t, s, id); turn.State != turnlog.StateEnded || turn.Disposition != turnlog.Unmapped || turn.NativeTurnID != "native-onboarding" {
		t.Fatalf("%+v", turn)
	}
}
