package chat

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
)

func testEffectAuthority(room *roomFixture, actor ManagedServiceActor, logical, operation string) EffectAuthority {
	sum := sha256.Sum256([]byte(logical))
	id, err := identity.GenerateFrom("cmd", bytes.NewReader(sum[:]))
	if err != nil {
		panic(err)
	}
	now := room.clock.Now().UnixMicro()
	_, err = room.store.DB().Exec(`INSERT OR IGNORE INTO plugin_service_commands(command_id,service_id,service_session_id,operation_id,operation_version,operation_destructive,arguments_json,result_schema_json,requester_role,requester_scope,idempotency_key,request_digest_sha256,state,revision,created_at_us,updated_at_us,dispatched_at_us) VALUES(?,?,?,?,1,1,'{}','{}','operator','operator',?,?,'dispatched',2,?,?,?)`, id, actor.ServiceID, actor.SessionID, operation, id, make([]byte, 32), now, now, now)
	if err != nil {
		panic(err)
	}
	return EffectAuthority{CommandID: id, Epoch: 1}
}

func registerNew(room *roomFixture, actor ManagedServiceActor, bindingID, origin, command string, subject *AgentSubject) (BindingRegistrationResult, error) {
	authority := testEffectAuthority(room, actor, command, "worker."+origin)
	return room.repo.RegisterWorkerBinding(room.ctx, actor, BindingRegistrationRequest{
		Mode: BindingRegisterNew, BindingID: bindingID, Origin: origin, CommandID: authority.CommandID, Subject: subject, EffectAuthority: authority,
	})
}

func confirmBinding(room *roomFixture, actor ManagedServiceActor, bindingID, memberID string) (BindingRegistrationResult, error) {
	authority := testEffectAuthority(room, actor, "confirm-"+bindingID+actor.SessionID, "controller.acquire")
	return room.repo.RegisterWorkerBinding(room.ctx, actor, BindingRegistrationRequest{
		Mode: BindingRegisterConfirm, BindingID: bindingID, MemberID: memberID, EffectAuthority: authority,
	})
}

// replaceServiceSession models a manager restart: a new service session for
// the same service at a new enablement revision.
func replaceServiceSession(t *testing.T, room *roomFixture, actor ManagedServiceActor) ManagedServiceActor {
	t.Helper()
	current := actor
	current.SessionID = mustGenerateID(t, "ses")
	current.EnablementRevision = actor.EnablementRevision + 1
	now := room.clock.Now().UnixMicro()
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{"UPDATE plugin_enablements SET revision=? WHERE service_id=?", []any{current.EnablementRevision, actor.ServiceID}},
		{`INSERT INTO plugin_service_sessions(session_id, service_id, enablement_revision, server_instance_id, status, issued_at_us, last_renewed_at_us, expires_at_us)
VALUES(?,?,?,'instance-a','active',?,?,?)`, []any{current.SessionID, actor.ServiceID, current.EnablementRevision, now, now, room.clock.Now().Add(time.Minute).UnixMicro()}},
		{"UPDATE plugin_service_current_sessions SET session_id=? WHERE service_id=?", []any{current.SessionID, actor.ServiceID}},
	} {
		if _, err := room.store.DB().Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	return current
}

func TestBindingRegistrationIsIdempotentAndServiceOwned(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)

	first, err := registerNew(room, manager, "binding-a", "spawn", "cmd-a", nil)
	if err != nil || first.Linked || first.Replayed || first.Origin != "spawn" {
		t.Fatalf("register = %#v, %v", first, err)
	}
	if replay, err := registerNew(room, manager, "binding-a", "spawn", "cmd-a", nil); err != nil || !replay.Replayed || replay.Linked {
		t.Fatalf("replay = %#v, %v", replay, err)
	}
	if _, err := registerNew(room, manager, "binding-a", "spawn", "cmd-other", nil); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("different body = %v", err)
	}
	subject := &AgentSubject{Namespace: "codex", Value: "spawn-subject"}
	if _, err := registerNew(room, manager, "binding-b", "spawn", "cmd-b", subject); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("spawn with subject = %v", err)
	}
	if _, err := registerNew(room, manager, "binding-c", "enroll", "cmd-c", nil); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("enroll without subject = %v", err)
	}

	// A binding registered by another service (one room enables one manager
	// service, so this is a former one) conflicts on every path.
	formerService := mustGenerateID(t, "svc")
	if _, err := room.store.DB().Exec(`INSERT INTO worker_bindings(binding_id, service_id, plugin_id, enablement_revision_registered, origin, command_id, registered_at_us)
VALUES('binding-former', ?, 'teamup.session-manager', 1, 'spawn', 'cmd-former', 1)`, formerService); err != nil {
		t.Fatal(err)
	}
	if _, err := registerNew(room, manager, "binding-former", "spawn", "cmd-former", nil); !errors.Is(err, ErrBindingConflict) {
		t.Fatalf("new over another service's binding = %v", err)
	}
	if _, err := confirmBinding(room, manager, "binding-former", ""); !errors.Is(err, ErrBindingConflict) {
		t.Fatalf("confirm of another service's binding = %v", err)
	}
	former := ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "codex", Value: "owned-former"}, DisplayName: "Owned", BindingID: "binding-former", AcquisitionID: "acquire-1"}
	if _, err := room.repo.ClaimManagedControl(room.ctx, manager, former); !errors.Is(err, ErrBindingConflict) {
		t.Fatalf("claim of another service's binding = %v", err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM agent_members WHERE connector_subject_value = 'owned-former'", 0)
	claim := ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "codex", Value: "owned-a"}, DisplayName: "Owned", BindingID: "binding-a", AcquisitionID: "acquire-1"}

	// A service-session replacement and re-enable keep the registration valid.
	restarted := replaceServiceSession(t, room, manager)
	if confirmed, err := confirmBinding(room, restarted, "binding-a", ""); err != nil || confirmed.Linked {
		t.Fatalf("confirm after restart = %#v, %v", confirmed, err)
	}
	claim.EffectAuthority = testEffectAuthority(room, restarted, "claim-after-restart", "controller.acquire")
	claimed, err := room.repo.ClaimManagedControl(room.ctx, restarted, claim)
	if err != nil {
		t.Fatalf("claim after restart = %v", err)
	}
	// A replay from the replacement service session cannot reuse the old
	// dispatch authority; confirm uses the replacement command instead.
	if _, err := registerNew(room, restarted, "binding-a", "spawn", "cmd-a", nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("old-session replay = %v", err)
	}
	linked, err := confirmBinding(room, restarted, "binding-a", claimed.MemberID)
	if err != nil || !linked.Linked || linked.MemberID != claimed.MemberID || linked.MemberEpoch != 1 {
		t.Fatalf("confirm linked = %#v, %v", linked, err)
	}
	if _, err := confirmBinding(room, restarted, "binding-a", ""); !errors.Is(err, ErrBindingConflict) {
		t.Fatalf("confirm naming it unlinked = %v", err)
	}
}

func TestEnrollLinksAtRegistrationAndClaimNeverResolvesTheReplacement(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	subject := AgentSubject{Namespace: "codex", Value: "enrolled-thread"}
	m1, _, err := room.repo.FindOrCreateAgent(room.ctx, subject, "Worker", "")
	if err != nil {
		t.Fatal(err)
	}
	registration, err := registerNew(room, manager, "binding-enroll", "enroll", "cmd-enroll", &subject)
	if err != nil || !registration.Linked || registration.MemberID != m1.ID || registration.MemberEpoch != 1 {
		t.Fatalf("enroll registration = %#v, %v", registration, err)
	}

	// I3: a linked claim presenting another conversation conflicts and changes nothing.
	wrong := ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "codex", Value: "another-thread"}, DisplayName: "Worker", BindingID: "binding-enroll", AcquisitionID: "acquire-1"}
	wrong.EffectAuthority = testEffectAuthority(room, manager, "wrong-enroll-claim", "controller.acquire")
	if _, err := room.repo.ClaimManagedControl(room.ctx, manager, wrong); !errors.Is(err, ErrBindingConflict) {
		t.Fatalf("claim with another subject = %v", err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM agent_members WHERE connector_subject_value = 'another-thread'", 0)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM agent_control_owners", 0)

	// M1 is dismissed before the claim, and J2 admits M2 for the same subject.
	if _, err := dismissMember(room, room.actor, m1.ID); err != nil {
		t.Fatal(err)
	}
	enableDismissedRejoin(t, room)
	m2 := mustEnroll(t, room, JoinRequest{Subject: subject, DisplayName: "Worker", AdapterID: "fixture", AdapterVersion: "1", IdempotencyKey: "j2"})
	if m2.Member.ID == m1.ID {
		t.Fatal("rejoin revived M1")
	}
	delayed := ManagedControlClaimRequest{Subject: subject, DisplayName: "Worker", BindingID: "binding-enroll", AcquisitionID: "acquire-1"}
	delayed.EffectAuthority = testEffectAuthority(room, manager, "delayed-enroll-claim", "controller.acquire")
	if _, err := room.repo.ClaimManagedControl(room.ctx, manager, delayed); !errors.Is(err, ErrMemberDismissed) {
		t.Fatalf("delayed claim = %v", err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM agent_control_owners WHERE member_id = ?", 0, m2.Member.ID)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM worker_bindings WHERE binding_id = 'binding-enroll' AND member_id = ?", 1, m1.ID)
	if _, err := confirmBinding(room, manager, "binding-enroll", m1.ID); !errors.Is(err, ErrMemberDismissed) {
		t.Fatalf("confirm of the dismissed incarnation = %v", err)
	}

	// An enroll of a subject whose only rows are retired is refused before any effect.
	retiredSubject := AgentSubject{Namespace: "codex", Value: "retired-thread"}
	retired, _, err := room.repo.FindOrCreateAgent(room.ctx, retiredSubject, "Worker", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dismissMember(room, room.actor, retired.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := registerNew(room, manager, "binding-retired", "enroll", "cmd-retired", &retiredSubject); !errors.Is(err, ErrMemberDismissed) {
		t.Fatalf("enroll of a retired subject = %v", err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM worker_bindings WHERE binding_id = 'binding-retired'", 0)
}

func TestLegacyBindingsAreConfirmedOrAdoptedButNeverResolvedBySubject(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	// Authority-free compatibility applies only to a row migration retained.
	if _, err := room.repo.RegisterWorkerBinding(room.ctx, manager, BindingRegistrationRequest{Mode: BindingRegisterConfirm, BindingID: "binding-unclaimed"}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("absent legacy adoption = %v", err)
	}
	// A binding naming a member the core never linked is refused.
	member, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "codex", Value: "legacy-thread"}, "Worker", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := confirmBinding(room, manager, "binding-unknown", member.ID); !errors.Is(err, ErrBindingNotRegistered) {
		t.Fatalf("confirm of an unknown linked binding = %v", err)
	}
	// A backfilled legacy row with no recorded service cannot prove ownership.
	if _, err := room.store.DB().Exec(`INSERT INTO worker_bindings(binding_id, origin, member_id, member_epoch)
VALUES('binding-no-service', 'legacy', ?, 1)`, member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := confirmBinding(room, manager, "binding-no-service", member.ID); !errors.Is(err, ErrBindingConflict) {
		t.Fatalf("confirm of a service-less legacy row = %v", err)
	}
}

func TestManagedAttachmentRequiresTheBindingsCurrentIncarnation(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	subject := AgentSubject{Namespace: "codex", Value: "attach-thread"}
	claim, err := claimRegistered(t, room, manager, ManagedControlClaimRequest{Subject: subject, DisplayName: "Worker", BindingID: "binding-attach", AcquisitionID: "acquire-1"})
	if err != nil {
		t.Fatal(err)
	}
	owner := manager
	owner.BindingID, owner.AcquisitionID, owner.OwnershipRevision = claim.Owner.BindingID, claim.Owner.AcquisitionID, claim.Owner.Revision
	owner.EffectAuthority = claim.Owner.EffectAuthority
	request := AgentSessionRequest{ManagedOwner: &owner, Subject: subject, DisplayName: "Worker", AdapterID: "fixture", AdapterVersion: "1"}
	attached, err := room.repo.IssueAgentSession(room.ctx, request)
	if err != nil {
		t.Fatalf("managed attach = %v", err)
	}
	if _, err := room.repo.CloseSession(room.ctx, attached.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec("UPDATE members SET authority_epoch = authority_epoch + 1 WHERE member_id = ?", claim.MemberID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.IssueAgentSession(room.ctx, request); !errors.Is(err, ErrMemberDismissed) {
		t.Fatalf("attach under a stale binding incarnation = %v", err)
	}
}

// The claim reports the epoch the binding captured, so the manager can confirm
// that exact incarnation later; inspect resolves only the live row.
func TestControlOwnerResultsCarryTheMemberEpoch(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	subject := AgentSubject{Namespace: "codex", Value: "epoch-thread"}
	if _, err := registerNew(room, manager, "binding-epoch", "spawn", "cmd-epoch", nil); err != nil {
		t.Fatal(err)
	}
	claimAuthority := testEffectAuthority(room, manager, "claim-epoch", "controller.acquire")
	claim, err := room.repo.ClaimManagedControl(room.ctx, manager, ManagedControlClaimRequest{Subject: subject, DisplayName: "Worker", BindingID: "binding-epoch", AcquisitionID: "acquire-1", EffectAuthority: claimAuthority})
	if err != nil || claim.MemberEpoch == nil || *claim.MemberEpoch != 1 {
		t.Fatalf("claim = %#v, %v", claim, err)
	}
	confirmed, err := confirmBinding(room, manager, "binding-epoch", claim.MemberID)
	if err != nil || confirmed.MemberEpoch != *claim.MemberEpoch {
		t.Fatalf("confirm after claim = %#v, %v", confirmed, err)
	}
	released, err := room.repo.ReleaseManagedControl(room.ctx, manager, ManagedControlReleaseRequest{MemberID: claim.MemberID, Owner: *claim.Owner})
	if err != nil || released.MemberEpoch == nil || *released.MemberEpoch != 1 {
		t.Fatalf("release = %#v, %v", released, err)
	}
	if missing, err := room.repo.InspectManagedControl(room.ctx, manager, AgentSubject{Namespace: "codex", Value: "nobody"}); err != nil || missing.MemberID != "" || missing.MemberEpoch != nil {
		t.Fatalf("inspect of an unknown subject = %#v, %v", missing, err)
	}

	// After a dismissal and a rejoin, inspect sees the live replacement only.
	if _, err := dismissMember(room, room.actor, claim.MemberID); err != nil {
		t.Fatal(err)
	}
	enableDismissedRejoin(t, room)
	replacement := mustEnroll(t, room, JoinRequest{Subject: subject, DisplayName: "Worker", AdapterID: "fixture", AdapterVersion: "1", IdempotencyKey: "rejoin"})
	inspected, err := room.repo.InspectManagedControl(room.ctx, manager, subject)
	if err != nil || inspected.MemberID != replacement.Member.ID || inspected.MemberEpoch == nil || *inspected.MemberEpoch != 1 || inspected.Owner != nil {
		t.Fatalf("inspect after rejoin = %#v, %v", inspected, err)
	}
}
