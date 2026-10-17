package chat

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"
)

func TestDismissalNativeDeletionRefusedAfterHistoricalReplay(t *testing.T) {
	room := newRoomFixture(t)
	agent, _ := attachManagedForDismissal(t, room, "delete-refusal")
	message := simplifiedSend(t, room, agent.Member.ID, "unread-refusal", "normal", "")
	request := dismissRequest(agent.Member, "new-true", true)
	if _, err := room.repo.DismissMember(room.ctx, room.actor, request); !errors.Is(err, ErrNativeDeletionUnsupported) {
		t.Fatalf("new true: %v", err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM members WHERE member_id=? AND status='active' AND revision=?", 1, agent.Member.ID, agent.Member.Revision)
	assertString(t, room.store.DB(), "SELECT state FROM mailbox_entries WHERE message_id=?", EntryUnread, message.Message.ID)
	for _, table := range []string{"member_dismissals", "member_control_requests", "control_outbox", "mailbox_notices"} {
		assertCount(t, room.store.DB(), "SELECT count(*) FROM "+table, 0)
	}
	if _, err := room.sessions.Authenticate(agent.Issued.Handle); err != nil {
		t.Fatalf("refusal revoked agent: %v", err)
	}
	// Seed the exact transaction the former policy permitted. Do not rewrite
	// an existing immutable request or weaken the new-request policy for setup.
	var historical DismissalOutcome
	err := room.repo.withWrite(room.ctx, func(tx *sql.Tx) error {
		var err error
		revision := agent.Member.Revision
		scope := actorScope(room.actor)
		historical, _, err = room.repo.cutoffTx(room.ctx, tx, room.actor, agent.Member, "dismiss", scope, &revision, true)
		if err != nil {
			return err
		}
		fingerprint, err := controlFingerprint(scope, request.MemberID, "dismiss", true, request.ExpectedRevision)
		if err != nil {
			return err
		}
		return recordControlRequestTx(room.ctx, tx, scope, "dismiss", request.IdempotencyKey, fingerprint, request.MemberID, true, &historical, room.clock.Now().UnixMicro())
	})
	if err != nil {
		t.Fatal(err)
	}
	replay, err := room.repo.DismissMember(room.ctx, room.actor, request)
	if err != nil || !replay.Replayed || string(replay.Response) != string(historical.Response) {
		t.Fatalf("historical true replay: %+v %v", replay, err)
	}
	request.DeleteNativeSession = false
	if _, err := room.repo.DismissMember(room.ctx, room.actor, request); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed historical key: %v", err)
	}
	request.IdempotencyKey, request.DeleteNativeSession = "another-true", true
	if _, err := room.repo.DismissMember(room.ctx, room.actor, request); !errors.Is(err, ErrNativeDeletionUnsupported) {
		t.Fatalf("new true after dismissal: %v", err)
	}
}

func dismissRequest(member Member, key string, deleteNative bool) DismissRequest {
	return DismissRequest{MemberID: member.ID, ExpectedRevision: member.Revision, Confirm: true, DeleteNativeSession: deleteNative, IdempotencyKey: key}
}

// attachManagedForDismissal attaches a managed member with a registered,
// claimed binding, so its dismissal owes a remove control.
func attachManagedForDismissal(t *testing.T, room *roomFixture, value string) (AgentAttachment, ManagedServiceActor) {
	t.Helper()
	manager := installManagedServiceFixture(t, room)
	subject := AgentSubject{Namespace: "codex", Value: value}
	claim, err := claimRegistered(t, room, manager, ManagedControlClaimRequest{Subject: subject, DisplayName: "Worker", BindingID: "binding-" + value, AcquisitionID: "acquire-1"})
	if err != nil {
		t.Fatal(err)
	}
	owner := manager
	owner.BindingID, owner.AcquisitionID, owner.OwnershipRevision = claim.Owner.BindingID, claim.Owner.AcquisitionID, claim.Owner.Revision
	owner.EffectAuthority = claim.Owner.EffectAuthority
	attached, err := room.repo.IssueAgentSession(room.ctx, AgentSessionRequest{ManagedOwner: &owner, Subject: subject, DisplayName: "Worker", AdapterID: "fixture", AdapterVersion: "1"})
	if err != nil {
		t.Fatal(err)
	}
	return attached, owner
}

// C1 §6.1: a fault after any step of the cutoff rolls the whole dismissal back.
func TestDismissalCutoffIsAtomic(t *testing.T) {
	for _, step := range cutoffSteps {
		t.Run(step, func(t *testing.T) {
			room := newRoomFixture(t)
			agent, _ := attachManagedForDismissal(t, room, "atomic-"+step)
			unread := simplifiedSend(t, room, agent.Member.ID, "atomic-unread-"+step, "normal", "")
			injected := fmt.Errorf("injected fault after %s", step)
			room.repo.cutoffFault = func(at string) error {
				if at == step {
					return injected
				}
				return nil
			}
			if _, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(agent.Member, "atomic", false)); !errors.Is(err, injected) {
				t.Fatalf("dismiss = %v", err)
			}
			db := room.store.DB()
			assertCountArgs(t, db, "SELECT count(*) FROM members WHERE member_id = ? AND status = 'active' AND authority_epoch = 1", 1, agent.Member.ID)
			assertCountArgs(t, db, "SELECT count(*) FROM agent_members WHERE member_id = ? AND retired_at_us IS NULL AND current_session_id = ?", 1, agent.Member.ID, agent.Issued.Session.ID)
			assertCountArgs(t, db, "SELECT count(*) FROM logical_sessions WHERE session_id = ? AND status = 'active'", 1, agent.Issued.Session.ID)
			assertCountArgs(t, db, "SELECT count(*) FROM channel_cohort_members WHERE member_id = ?", 1, agent.Member.ID)
			assertString(t, db, "SELECT state FROM mailbox_entries WHERE message_id = ?", EntryUnread, unread.Message.ID)
			for _, table := range []string{"member_dismissals", "member_control_requests", "control_outbox", "mailbox_notices"} {
				assertCount(t, db, "SELECT count(*) FROM "+table, 0)
			}
			if _, err := room.sessions.Authenticate(agent.Issued.Handle); err != nil {
				t.Fatalf("the rolled-back dismissal revoked the session: %v", err)
			}

			// Without the fault the same request commits.
			room.repo.cutoffFault = nil
			if outcome, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(agent.Member, "atomic", false)); err != nil || outcome.Result != DismissalDismissed {
				t.Fatalf("dismiss after fault = %#v, %v", outcome, err)
			}
		})
	}
}

// After the cutoff every old-incarnation effect fails.
func TestDismissalCutsOffEveryOldEffect(t *testing.T) {
	room := newRoomFixture(t)
	agent, owner := attachManagedForDismissal(t, room, "cutoff")
	created, err := room.repo.CreateChannel(room.ctx, room.actor, "archived-key", "archived", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec("INSERT INTO channel_cohort_members(channel_id, member_id, added_at_us) VALUES(?, ?, 1)", created.Channel.ID, agent.Member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ArchiveChannel(room.ctx, room.actor, created.Channel.ID, created.Channel.Revision); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM channel_cohort_members WHERE member_id = ?", 2, agent.Member.ID)
	outcome, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(agent.Member, "cutoff", false))
	if err != nil || outcome.Member.AuthorityEpoch != 2 {
		t.Fatalf("dismiss = %#v, %v", outcome, err)
	}
	if _, err := room.repo.Heartbeat(room.ctx, agent.Issued.Handle); err == nil {
		t.Error("heartbeat after dismissal")
	}
	actor := ActorFromSession(agent.Issued.Session)
	if _, err := room.repo.SendMessage(room.ctx, actor, SendMessageRequest{IdempotencyKey: "after", ChannelID: room.boot.Global.ID, ContentFormat: "text/plain", ContentText: "hi"}); err == nil {
		t.Error("send after dismissal")
	}
	attach := AgentSessionRequest{ManagedOwner: &owner, Subject: AgentSubject{Namespace: "codex", Value: "cutoff"}, DisplayName: "Worker", AdapterID: "fixture", AdapterVersion: "1"}
	if _, err := room.repo.IssueAgentSession(room.ctx, attach); !errors.Is(err, ErrMemberDismissed) {
		t.Errorf("managed attach after dismissal = %v", err)
	}
	if _, err := room.repo.ClaimManagedControl(room.ctx, owner, ManagedControlClaimRequest{Subject: attach.Subject, DisplayName: "Worker", BindingID: owner.BindingID, AcquisitionID: "acquire-2", ExpectedRevision: owner.OwnershipRevision, EffectAuthority: owner.EffectAuthority}); !errors.Is(err, ErrMemberDismissed) {
		t.Errorf("claim after dismissal = %v", err)
	}
	// Cohorts of archived channels are removed too (Q3).
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM channel_cohort_members WHERE member_id = ?", 0, agent.Member.ID)
}

// C1 §6.6 (core half): the cutoff writes one remove control per linked
// binding, with the captured identities and options.
func TestDismissalWritesTheControlOutbox(t *testing.T) {
	room := newRoomFixture(t)
	managed, owner := attachManagedForDismissal(t, room, "outbox")
	outcome, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(managed.Member, "outbox", false))
	if err != nil || outcome.Cleanup != CleanupPending {
		t.Fatalf("dismiss = %#v, %v", outcome, err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM control_outbox WHERE dismissal_id = ? AND binding_id = ? AND member_id = ?
AND member_epoch_captured = 1 AND kind = 'remove' AND options_json = '{"delete_native_session":false}' AND consumed_at_us IS NULL`,
		1, outcome.DismissalID, owner.BindingID, managed.Member.ID)
	record, err := room.repo.GetDismissal(room.ctx, managed.Member.ID)
	if err != nil || record.Cleanup != CleanupPending || len(record.Controls) != 1 || record.Controls[0].BindingID != owner.BindingID ||
		record.Kind != "dismiss" || record.DeleteNativeSession == nil || *record.DeleteNativeSession ||
		record.DeliveryDisposition != "entries_closed" || record.NoticeDisposition != "created" {
		t.Fatalf("dismissal record = %#v, %v", record, err)
	}

	// Consumption alone never implies cleanup completion. Only a typed final
	// summary can be reported; pending/unknown are manager obligation states.
	if _, err := room.store.DB().Exec("UPDATE control_outbox SET consumed_at_us = created_at_us WHERE dismissal_id = ?", outcome.DismissalID); err != nil {
		t.Fatal(err)
	}
	consumed, err := room.repo.GetDismissal(room.ctx, managed.Member.ID)
	if err != nil || consumed.Cleanup != CleanupPending || consumed.Controls[0].ConsumedAt == nil {
		t.Fatalf("consumed control without a final result = %#v, %v", consumed, err)
	}

	byoc := mustAttachAgent(t, room, "no-binding")
	plain, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(byoc.Member, "plain", false))
	if err != nil || plain.Cleanup != CleanupNone {
		t.Fatalf("dismiss without a binding = %#v, %v", plain, err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM control_outbox WHERE dismissal_id = ?", 0, plain.DismissalID)
	if _, err := room.repo.GetDismissal(room.ctx, room.boot.Human.ID); !errors.Is(err, ErrNotDismissed) {
		t.Fatalf("dismissal of a member never dismissed = %v", err)
	}
}

// C1 §6.3 and §6.5b: replay before the revision check, conflicts, options.
func TestDismissalReplayIsExactAndOptionsAreNotUpgraded(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "replay")
	first, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(agent.Member, "k1", false))
	if err != nil || first.Replayed {
		t.Fatal(err)
	}
	// The exact retry carries the now-stale revision and returns the record.
	retry, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(agent.Member, "k1", false))
	if err != nil || !retry.Replayed || string(retry.Response) != string(first.Response) {
		t.Fatalf("retry = %#v, %v", retry, err)
	}
	if _, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(agent.Member, "k1", true)); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("conflicting retry = %v", err)
	}
	current, err := room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = room.repo.DismissMember(room.ctx, room.actor, dismissRequest(current, "k2", true))
	if !errors.Is(err, ErrNativeDeletionUnsupported) {
		t.Fatalf("new deletion request = %v", err)
	}
	same, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(current, "k3", false))
	if err != nil || same.Result != DismissalAlreadyDismissed {
		t.Fatalf("same options = %#v, %v", same, err)
	}
	if again, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(agent.Member, "k1", false)); err != nil || string(again.Response) != string(first.Response) {
		t.Fatalf("original replay after later requests = %#v, %v", again, err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT authority_epoch FROM members WHERE member_id = ?", 2, agent.Member.ID)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM member_dismissals", 1)
}

// C1 §6.8: an unconfirmed or stale request has no effect.
func TestDismissalNeedsConfirmationAndTheCurrentRevision(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "confirm")
	unconfirmed := dismissRequest(agent.Member, "c1", false)
	unconfirmed.Confirm = false
	if _, err := room.repo.DismissMember(room.ctx, room.actor, unconfirmed); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("unconfirmed = %v", err)
	}
	stale := dismissRequest(agent.Member, "c2", false)
	stale.ExpectedRevision++
	if _, err := room.repo.DismissMember(room.ctx, room.actor, stale); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale = %v", err)
	}
	if _, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(room.boot.Human, "c3", false)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("human target = %v", err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM member_dismissals", 0)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM member_control_requests", 0)
}

// C1 §6.7 and Q4: leave returns its response once; a managed leave owes a
// remove for its exact binding; leave then dismiss gives one record.
func TestLeaveIsFinalAndOnce(t *testing.T) {
	room := newRoomFixture(t)
	managed, owner := attachManagedForDismissal(t, room, "leaver")
	actor := ActorFromSession(managed.Issued.Session)
	left, err := room.repo.LeaveRoom(room.ctx, actor, "leave-1")
	if err != nil || left.Result != DismissalDismissed || left.Cleanup != CleanupPending || left.Member.AuthorityEpoch != 2 {
		t.Fatalf("leave = %#v, %v", left, err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM control_outbox WHERE dismissal_id = ? AND binding_id = ?", 1, left.DismissalID, owner.BindingID)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM member_dismissals WHERE dismissal_id = ? AND kind = 'leave' AND revision_confirmed IS NULL", 1, left.DismissalID)
	// The session is revoked in the same commit: the next call fails.
	if _, err := room.repo.LeaveRoom(room.ctx, actor, "leave-1"); err == nil {
		t.Fatal("a second leave call succeeded")
	}
	// A later admin dismissal finds the one record and advances nothing.
	current, err := room.repo.GetMember(room.ctx, managed.Member.ID)
	if err != nil {
		t.Fatal(err)
	}
	dismissed, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(current, "after-leave", false))
	if err != nil || dismissed.Result != DismissalAlreadyDismissed || dismissed.DismissalID != left.DismissalID {
		t.Fatalf("dismiss after leave = %#v, %v", dismissed, err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT authority_epoch FROM members WHERE member_id = ?", 2, managed.Member.ID)
	if _, err := room.repo.LeaveRoom(room.ctx, room.actor, "operator-leave"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("operator leave = %v", err)
	}
}
