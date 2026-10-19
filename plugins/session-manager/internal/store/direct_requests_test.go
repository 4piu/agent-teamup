package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

// One request per (author, key): the same request returns the message it made,
// whatever state it has reached; a different one is a conflict; the key record
// holds a digest and the turn, never the text; and it goes with the turn.
func TestSendDirectIsIdempotentByAuthorAndKey(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_send_keyed")
	request := DirectRequest{BindingID: b.ID, AuthorMemberID: "mem_author", Text: "keep this private"}
	first, replayed, err := s.SendDirect(ctx, request, "key-1")
	if err != nil || replayed {
		t.Fatal(first, replayed, err)
	}
	again, replayed, err := s.SendDirect(ctx, request, "key-1")
	if err != nil || !replayed || again.Turn.TurnID != first.Turn.TurnID {
		t.Fatalf("%+v %v %v", again, replayed, err)
	}
	other := request
	other.Text = "different"
	if _, _, err := s.SendDirect(ctx, other, "key-1"); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("different request, same key = %v", err)
	}
	// Another author's key is another key.
	stranger := request
	stranger.AuthorMemberID = "mem_other"
	if second, replayed, err := s.SendDirect(ctx, stranger, "key-1"); err != nil || replayed || second.Turn.TurnID == first.Turn.TurnID {
		t.Fatalf("%+v %v %v", second, replayed, err)
	}
	for _, bad := range []string{"", "has space", strings.Repeat("k", 129)} {
		if _, _, err := s.SendDirect(ctx, request, bad); err == nil {
			t.Fatalf("key %q accepted", bad)
		}
	}
	// A replay after admission still returns the kept payload until correlation.
	if _, err := s.BeginDirectSubmission(ctx, first.Turn.TurnID, b.NativeLocator, first.Turn.NativeInputID, "header\n\nkeep this private"); err != nil {
		t.Fatal(err)
	}
	if err := s.Admit(ctx, first.Turn.TurnID, "native", time.Now()); err != nil {
		t.Fatal(err)
	}
	if kept, err := s.GetDirect(ctx, first.Turn.TurnID); err != nil || kept.AttemptState != turnlog.AttemptAdmitted {
		t.Fatalf("admitted payload = %+v, %v", kept, err)
	}
	taken, replayed, err := s.SendDirect(ctx, request, "key-1")
	if err != nil || !replayed || taken.Turn.State != turnlog.StateSubmitted || taken.Text != request.Text || taken.SubmittedText == "" {
		t.Fatalf("%+v %v %v", taken, replayed, err)
	}
	// The key record holds no text.
	var count int
	if err := s.db.QueryRow(`SELECT count(*) FROM manager_direct_requests WHERE request_digest LIKE '%private%' OR idempotency_key LIKE '%private%'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("%d %v", count, err)
	}
	for _, column := range []string{"author_member_id", "idempotency_key", "request_digest", "binding_id", "turn_id", "created_at"} {
		if n := countRows(t, s, `SELECT count(*) FROM pragma_table_info('manager_direct_requests') WHERE name=?`, column); n != 1 {
			t.Fatalf("column %s", column)
		}
	}
}

func TestKeyRecordsFollowTheirTurnsOutOfRetention(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	s.SetTurnLogRetention(1)
	b := managed(t, s, "cmd_key_prune")
	var firstTurn string
	for i, key := range []string{"k-old", "k-new"} {
		message, _, err := s.SendDirect(ctx, DirectRequest{BindingID: b.ID, AuthorMemberID: "mem_author", Text: "m" + key}, key)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			firstTurn = message.Turn.TurnID
		}
		if err := s.CancelDirect(ctx, message.Turn.TurnID, "mem_author", false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.GetTurn(ctx, firstTurn); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the oldest finished record was not pruned: %v", err)
	}
	if n := countRows(t, s, `SELECT count(*) FROM manager_direct_requests`); n != 1 {
		t.Fatalf("key records = %d, want only the one that names a kept turn", n)
	}
	// The pruned message's key is free again.
	if _, replayed, err := s.SendDirect(ctx, DirectRequest{BindingID: b.ID, AuthorMemberID: "mem_author", Text: "mk-old"}, "k-old"); err != nil || replayed {
		t.Fatalf("%v %v", replayed, err)
	}
}

// Busy has no effect: a direct message goes back to waiting, in its place, with
// its text. Any other definite refusal ends it.
func TestBusyAnswerReturnsADirectMessageToWaiting(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_busy")
	message, _, err := s.SendDirect(ctx, DirectRequest{BindingID: b.ID, AuthorMemberID: "mem_author", Text: "wait"}, "k")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginDirectSubmission(ctx, message.Turn.TurnID, b.NativeLocator, message.Turn.NativeInputID, "H\n\nwait"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetDirect(ctx, message.Turn.TurnID); got.SubmittedText != "H\n\nwait" || got.AttemptState != turnlog.AttemptAttempting {
		t.Fatalf("%+v", got)
	}
	if err := s.Reject(ctx, message.Turn.TurnID, turnlog.ReasonBusy); err != nil {
		t.Fatal(err)
	}
	back, err := s.GetDirect(ctx, message.Turn.TurnID)
	if err != nil || back.Turn.State != turnlog.StatePending || back.Text != "wait" || back.AttemptState != turnlog.AttemptQueued || back.SubmittedText != "" || back.Turn.SubmittedAt != nil {
		t.Fatalf("%+v %v", back, err)
	}
	if _, found, _ := s.NextDirect(ctx, b.ID); !found {
		t.Fatal("not at the head of the queue")
	}
	// A wake the harness called busy is a rejection, as before.
	wake, _ := s.Submit(ctx, wakeSubmission(b, newInput(t)))
	if err := s.Reject(ctx, wake, turnlog.ReasonBusy); err != nil {
		t.Fatal(err)
	}
	if turnOf(t, s, wake).State != turnlog.StateRejected {
		t.Fatal("a wake the harness found busy must stay a visible rejection")
	}
	// Another refusal ends the message and deletes its text.
	if _, err := s.BeginDirectSubmission(ctx, message.Turn.TurnID, b.NativeLocator, message.Turn.NativeInputID, "H\n\nwait"); err != nil {
		t.Fatal(err)
	}
	if err := s.Reject(ctx, message.Turn.TurnID, "native_not_executed"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetDirect(ctx, message.Turn.TurnID); got.Turn.State != turnlog.StateRejected || got.Text != "" {
		t.Fatalf("%+v", got)
	}
}

// Send again is atomic and keyed: the new message exists with new IDs from the
// kept text, the old payload is gone, the same key returns the new one, and a
// message that is not uncertain cannot be sent again.
func TestResendDirectKeyedMakesAFreshMessageAndDeletesTheOldPayload(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_resend_keyed")
	old := attempting(t, s, b, "kept text")
	if _, _, err := s.ResendDirectKeyed(ctx, old.Turn.TurnID, "mem_author", false, "again"); !errors.Is(err, ErrPhase) {
		t.Fatalf("resend of an attempting message = %v", err)
	}
	if _, err := s.Reconcile(ctx, turnlog.Reconciliation{Finders: map[string]turnlog.Finder{"codex-app-server": &fakeFinder{finding: turnlog.Finding{Session: turnlog.SessionPresent}}}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ResendDirectKeyed(ctx, old.Turn.TurnID, "mem_stranger", false, "again"); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("stranger = %v", err)
	}
	fresh, replayed, err := s.ResendDirectKeyed(ctx, old.Turn.TurnID, "mem_author", false, "again")
	if err != nil || replayed || fresh.Text != "kept text" || fresh.Turn.DirectMessageID == old.Turn.DirectMessageID ||
		fresh.Turn.NativeInputID == old.Turn.NativeInputID || fresh.Turn.TurnID == old.Turn.TurnID || fresh.Turn.State != turnlog.StatePending {
		t.Fatalf("%+v %v %v", fresh, replayed, err)
	}
	if got, _ := s.GetDirect(ctx, old.Turn.TurnID); got.Text != "" || got.AttemptState != "" || got.Turn.State != turnlog.StateSubmitted {
		t.Fatalf("the old message: %+v", got)
	}
	if again, replayed, err := s.ResendDirectKeyed(ctx, old.Turn.TurnID, "mem_author", false, "again"); err != nil || !replayed || again.Turn.TurnID != fresh.Turn.TurnID {
		t.Fatalf("%+v %v %v", again, replayed, err)
	}
	if _, _, err := s.ResendDirectKeyed(ctx, old.Turn.TurnID, "mem_author", false, "other-key"); !errors.Is(err, ErrPhase) {
		t.Fatalf("the payload is already gone: %v", err)
	}
}

func TestQueuedBindingsAndTheUncertainLookup(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	a, b := managed(t, s, "cmd_q_a"), managed(t, s, "cmd_q_b")
	if _, _, err := s.SendDirect(ctx, DirectRequest{BindingID: b.ID, AuthorMemberID: "mem_author", Text: "x"}, "k"); err != nil {
		t.Fatal(err)
	}
	ids, err := s.QueuedDirectBindings(ctx)
	if err != nil || len(ids) != 1 || ids[0] != b.ID {
		t.Fatalf("%v %v (a=%s)", ids, err, a.ID)
	}
	if uncertain, _ := s.HasUncertainDirect(ctx); uncertain {
		t.Fatal("nothing is uncertain yet")
	}
	attempting(t, s, a, "y")
	if _, err := s.Reconcile(ctx, turnlog.Reconciliation{Finders: map[string]turnlog.Finder{"codex-app-server": &fakeFinder{finding: turnlog.Finding{Session: turnlog.SessionPresent}}}}); err != nil {
		t.Fatal(err)
	}
	if uncertain, _ := s.HasUncertainDirect(ctx); !uncertain {
		t.Fatal("the reconciled message is uncertain")
	}
}

// A direct message whose answer cannot be told, or whose turn ends with no
// admission, is uncertain at once: it is not left attempting, which no
// in-session path would ever settle. An admitted payload is deleted when its
// turn settles.
func TestUncertainAnswerAndUnadmittedEndMoveTheAttemptToUncertain(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	for name, settle := range map[string]func(turnID string) error{
		"uncertain answer": func(id string) error { return s.Uncertain(ctx, id, "connection reset") },
		"end unadmitted": func(id string) error {
			return s.End(ctx, id, turnlog.Terminal{Disposition: turnlog.ConnectionLost, At: time.Now()})
		},
	} {
		b := managed(t, s, "cmd_u_"+strings.ReplaceAll(name, " ", "_"))
		message := attempting(t, s, b, name)
		if err := settle(message.Turn.TurnID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := s.GetDirect(ctx, message.Turn.TurnID)
		if err != nil || got.AttemptState != turnlog.AttemptUncertain || got.Text != name {
			t.Fatalf("%s: %+v %v", name, got, err)
		}
		if uncertain, _ := s.HasUncertainDirect(ctx); !uncertain {
			t.Fatalf("%s: nothing is reported uncertain", name)
		}
	}
	b := managed(t, s, "cmd_u_admitted")
	message := attempting(t, s, b, "admitted")
	if err := s.Admit(ctx, message.Turn.TurnID, "native", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.End(ctx, message.Turn.TurnID, turnlog.Terminal{Disposition: turnlog.Completed, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetDirect(ctx, message.Turn.TurnID); got.Text != "" || got.AttemptState != "" {
		t.Fatalf("an admitted message kept %+v", got)
	}
}

func TestAdmittedUncorrelatedPayloadIsDeletedOnConnectionLost(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_admitted_connection_lost")
	message := attempting(t, s, b, "admitted but not correlated")
	if err := s.Admit(ctx, message.Turn.TurnID, "native-missing", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetDirect(ctx, message.Turn.TurnID); err != nil || got.AttemptState != turnlog.AttemptAdmitted {
		t.Fatalf("before end = %+v, %v", got, err)
	}
	if err := s.End(ctx, message.Turn.TurnID, turnlog.Terminal{Disposition: turnlog.ConnectionLost, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetDirect(ctx, message.Turn.TurnID); err != nil || got.Text != "" || got.AttemptState != "" {
		t.Fatalf("after end = %+v, %v", got, err)
	}
}

func TestDirectSteerIdempotencyRecordsFirstOutcome(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_steer_keyed")
	first, err := s.EnqueueDirect(ctx, DirectRequest{BindingID: b.ID, AuthorMemberID: "mem_author", Text: "first"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.EnqueueDirect(ctx, DirectRequest{BindingID: b.ID, AuthorMemberID: "mem_author", Text: "second"})
	if err != nil {
		t.Fatal(err)
	}
	record, replayed, err := s.ClaimDirectSteer(ctx, "mem_author", "steer-key", first.Turn.TurnID)
	if err != nil || replayed || record.Outcome != "claimed" {
		t.Fatalf("claim = %+v %v %v", record, replayed, err)
	}
	if err := s.FinishDirectSteer(ctx, "mem_author", "steer-key", "accepted", "", "native-running"); err != nil {
		t.Fatal(err)
	}
	record, replayed, err = s.ClaimDirectSteer(ctx, "mem_author", "steer-key", first.Turn.TurnID)
	if err != nil || !replayed || record.Outcome != "accepted" || record.SteeredInto != "native-running" {
		t.Fatalf("replay = %+v %v %v", record, replayed, err)
	}
	if _, _, err := s.ClaimDirectSteer(ctx, "mem_author", "steer-key", second.Turn.TurnID); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("conflict = %v", err)
	}
}

func TestClaimedSteerRestartReconcilesFoundOrUncertainWithoutResend(t *testing.T) {
	for _, found := range []bool{true, false} {
		t.Run(map[bool]string{true: "found", false: "absent"}[found], func(t *testing.T) {
			ctx := context.Background()
			s := testStore(t, testProjectID)
			b := managed(t, s, "cmd_steer_restart")
			message, err := s.EnqueueDirect(ctx, DirectRequest{BindingID: b.ID, AuthorMemberID: "mem_author", Text: "steer me"})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.ClaimDirectSteer(ctx, "mem_author", "steer-key", message.Turn.TurnID); err != nil {
				t.Fatal(err)
			}
			if err := s.SetDirectSteerMode(ctx, "mem_author", "steer-key", "steer"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.BeginDirectSubmission(ctx, message.Turn.TurnID, b.NativeLocator, message.Turn.NativeInputID, "header\n\nsteer me"); err != nil {
				t.Fatal(err)
			}
			finder := &fakeFinder{finding: turnlog.Finding{Found: found, Session: turnlog.SessionPresent, NativeTurnID: "native-running"}}
			if _, err := s.Reconcile(ctx, turnlog.Reconciliation{Finders: map[string]turnlog.Finder{b.AdapterID: finder}}); err != nil {
				t.Fatal(err)
			}
			record, replayed, err := s.ClaimDirectSteer(ctx, "mem_author", "steer-key", message.Turn.TurnID)
			if err != nil || !replayed {
				t.Fatalf("record=%+v replayed=%v err=%v", record, replayed, err)
			}
			turn := turnOf(t, s, message.Turn.TurnID)
			if found {
				if record.Outcome != "accepted" || record.SteeredInto != "native-running" || turn.SteeredInto != "native-running" {
					t.Fatalf("found record=%+v turn=%+v", record, turn)
				}
			} else if record.Outcome != "uncertain" || turn.Error != turnlog.DeliveryUncertain {
				t.Fatalf("absent record=%+v turn=%+v", record, turn)
			}
		})
	}
}
