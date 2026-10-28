package chat

import (
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/storage"
)

func TestSendMessageSignalsDurableSubscribers(t *testing.T) {
	room := newRoomFixture(t)
	registration, _, err := room.repo.RegisterLive(room.ctx, room.operator.Handle)
	if err != nil {
		t.Fatal(err)
	}
	defer room.repo.UnregisterLive(registration)
	if _, err := room.repo.CaptureLive(room.ctx, registration); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.SendMessage(room.ctx, room.actor,
		basicMessageRequest(room, "wake-message", []string{room.boot.Human.ID})); err != nil {
		t.Fatal(err)
	}
	select {
	case <-registration.DurableWake():
	case <-time.After(time.Second):
		t.Fatal("message accepted did not wake durable subscriber")
	}
}

func TestMergedPublicEventPagingCrossesOverwriteRetirementAndGaps(t *testing.T) {
	room := newRoomFixture(t)
	serviceID, _ := identity.Generate("svc")
	eventID1, _ := identity.Generate("evt")
	eventID2, _ := identity.Generate("evt")
	now := room.clock.Now().UnixMicro()
	tx, err := room.store.BeginWrite(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.Exec(`INSERT INTO plugin_enablements(plugin_id,component_kind,service_id,enabled,approved_registration_path,approved_registration_revision,revision,created_at_us,updated_at_us) VALUES('fixture.merged','service',?,1,'/fixture',1,1,?,?)`, serviceID, now, now); err != nil {
		t.Fatal(err)
	}
	sequence1, _ := storage.AllocateProjectSequence(room.ctx, tx)
	if _, err := tx.Exec(`INSERT INTO durable_events(sequence,event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,service_generation,lifecycle_state,payload_json) VALUES(?,?,'service.runtime.updated',1,?,'system','service',?,1,'ready','{}')`, sequence1, eventID1, now, serviceID); err != nil {
		t.Fatal(err)
	}
	sequence2, _ := storage.AllocateProjectSequence(room.ctx, tx)
	if _, err := tx.Exec(`INSERT INTO service_resources(service_id,resource_type,resource_id,generation,revision,tombstone,retired,sequence,updated_at_us) VALUES(?,'binding','one',1,1,0,0,?,?)`, serviceID, sequence2, now); err != nil {
		t.Fatal(err)
	}
	sequence3, _ := storage.AllocateProjectSequence(room.ctx, tx)
	if _, err := tx.Exec(`INSERT INTO durable_events(sequence,event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,service_generation,payload_json) VALUES(?,?,'service.resources.reset',1,?,'system','service',?,1,'{}')`, sequence3, eventID2, now, serviceID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	first, err := room.repo.ListPublicEvents(room.ctx, EventViewer{}, sequence1-1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Events) != 2 || first.Events[0].Sequence != sequence1 || first.Events[1].Sequence != sequence2 || first.ThroughSequence != sequence2 || !first.HasMore {
		t.Fatalf("first merged page = %#v", first)
	}
	if first.Events[0].LifecycleState != "ready" || first.Events[0].ServiceGeneration == nil || *first.Events[0].ServiceGeneration != 1 || first.Events[1].Tombstone == nil || *first.Events[1].Tombstone || first.Events[1].ActorServiceID != serviceID {
		t.Fatalf("lifecycle/resource envelopes = %#v", first.Events)
	}
	tx, err = room.store.BeginWrite(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	sequence4, _ := storage.AllocateProjectSequence(room.ctx, tx)
	if _, err := tx.Exec(`UPDATE service_resources SET sequence=?,revision=2 WHERE service_id=? AND resource_id='one'`, sequence4, serviceID); err != nil {
		t.Fatal(err)
	}
	sequence5, _ := storage.AllocateProjectSequence(room.ctx, tx)
	if _, err := tx.Exec(`INSERT INTO service_resources(service_id,resource_type,resource_id,generation,revision,tombstone,retired,sequence,updated_at_us) VALUES(?,'binding','retired',1,1,0,1,?,?)`, serviceID, sequence5, now); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	second, err := room.repo.ListPublicEvents(room.ctx, EventViewer{}, first.ThroughSequence, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Events) != 2 || second.Events[0].Sequence != sequence3 || second.Events[1].Sequence != sequence4 || second.ThroughSequence != sequence4 || !second.HasMore {
		t.Fatalf("second merged page = %#v", second)
	}
	last, err := room.repo.ListPublicEvents(room.ctx, EventViewer{}, second.ThroughSequence, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(last.Events) != 0 || last.ThroughSequence != sequence5 || last.HasMore {
		t.Fatalf("gap/retirement page = %#v", last)
	}
}

func TestSessionLifecycleDoesNotAppendEventsAndDetachPayloadIsSanitized(t *testing.T) {
	room := newRoomFixture(t)
	before := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	unattached, err := room.repo.IssueOperatorSession(room.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.CloseSession(room.ctx, unattached.Handle); err != nil {
		t.Fatal(err)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events"); got != before {
		t.Fatalf("operator session lifecycle appended %d durable events", got-before)
	}

	agent := mustAttachAgent(t, room, "eventless-session")
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type LIKE 'session.%'"); got != 0 {
		t.Fatalf("session event count after attach = %d", got)
	}
	if _, err := room.repo.DetachCurrentSession(room.ctx, room.actor, agent.Member.ID, agent.Member.Revision); err != nil {
		t.Fatal(err)
	}
	var payload string
	if err := room.store.DB().QueryRow(`SELECT payload_json FROM durable_events
WHERE event_type = 'member.session.detached' ORDER BY sequence DESC LIMIT 1`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if payload != "{}" || strings.Contains(payload, agent.Issued.Session.ID) {
		t.Fatalf("detach payload leaked session identity: %s", payload)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type LIKE 'session.%'"); got != 0 {
		t.Fatalf("session event count after detach = %d", got)
	}
	reattached, err := room.attachAgent(testAgentRequest("eventless-session"))
	if err != nil {
		t.Fatal(err)
	}
	if err := room.repo.ShutdownSessions(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertString(t, room.store.DB(), "SELECT status FROM logical_sessions WHERE session_id = ?", "revoked", reattached.Issued.Session.ID)
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type LIKE 'session.%'"); got != 0 {
		t.Fatalf("session event count after shutdown = %d", got)
	}
}

func TestPublicEventProjectionFiltersPrivateRowsAndAdvancesCursor(t *testing.T) {
	room := newRoomFixture(t)
	start := queryCount(t, room.store.DB(), "SELECT coalesce(max(sequence), 0) FROM durable_events")
	legacySessionID, err := identity.Generate("ses")
	if err != nil {
		t.Fatal(err)
	}
	legacyEventID, _ := identity.Generate("evt")
	if _, err := room.store.DB().Exec(`INSERT INTO durable_events(
event_id, event_type, schema_version, committed_at_us, actor_role,
affected_entity_type, affected_entity_id, operation, payload_json
) VALUES(?, 'session.closed', 1, ?, 'system', 'session', ?, 'private.close', '{"handle":"secret"}')`,
		legacyEventID, room.clock.Now().UnixMicro(), legacySessionID); err != nil {
		t.Fatal(err)
	}
	detachEventID, _ := identity.Generate("evt")
	if _, err := room.store.DB().Exec(`INSERT INTO durable_events(
event_id, event_type, schema_version, committed_at_us, actor_role,
actor_member_id, affected_entity_type, affected_entity_id, affected_revision,
operation, idempotency_key, payload_json
) VALUES(?, 'member.session.detached', 1, ?, 'operator', ?, 'member', ?, 7,
'private.detach', 'secret-key', ?)`, detachEventID, room.clock.Now().UnixMicro(), room.boot.Human.ID,
		room.boot.Human.ID, `{"session_id":"`+legacySessionID+`","connector_subject":"secret"}`); err != nil {
		t.Fatal(err)
	}
	unknownEventID, _ := identity.Generate("evt")
	if _, err := room.store.DB().Exec(`INSERT INTO durable_events(
event_id, event_type, schema_version, committed_at_us, actor_role,
affected_entity_type, affected_entity_id, payload_json
) VALUES(?, 'private.connector.rotated', 1, ?, 'system', 'member', ?, '{}')`,
		unknownEventID, room.clock.Now().UnixMicro(), room.boot.Human.ID); err != nil {
		t.Fatal(err)
	}
	// These deliberately injected legacy/private rows bypass the production
	// insert helper, so advance the allocator exactly as a committed writer
	// would before testing the public watermark.
	if _, err := room.store.DB().Exec(`UPDATE project_sequence
SET next = (SELECT max(sequence) + 1 FROM durable_events) WHERE singleton = 1`); err != nil {
		t.Fatal(err)
	}

	first, err := room.repo.ListPublicEvents(room.ctx, EventViewer{}, int64(start), 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Events) != 1 || first.Events[0].EventType != "member.session.detached" ||
		first.Events[0].ResourceID != room.boot.Human.ID || first.ThroughSequence <= int64(start) || !first.HasMore {
		t.Fatalf("first projected page = %#v", first)
	}
	second, err := room.repo.ListPublicEvents(room.ctx, EventViewer{}, first.ThroughSequence, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Events) != 0 || second.ThroughSequence <= first.ThroughSequence || second.HasMore {
		t.Fatalf("filtered suffix did not safely advance = %#v", second)
	}
	if _, err := room.repo.ListPublicEvents(room.ctx, EventViewer{}, second.ThroughSequence+1, 1); !errors.Is(err, ErrCursorBeyondWatermark) {
		t.Fatalf("cursor beyond watermark = %v", err)
	}
}

func TestPublicEventProjectionIncludesServiceEnablementChanges(t *testing.T) {
	serviceID, err := identity.Generate("svc")
	if err != nil {
		t.Fatal(err)
	}
	revision := int64(2)
	event, ok := projectPublicEvent(storedPublicEvent{
		sequence: 1, eventType: "service.enablement.updated", schemaVersion: 1,
		committedAtUS: time.Now().UnixMicro(), actorRole: "operator",
		entityType: "service", entityID: serviceID,
		revision: sql.NullInt64{Int64: revision, Valid: true},
	})
	if !ok || event.ResourceType != "service" || event.ResourceID != serviceID ||
		event.ResourceRevision == nil || *event.ResourceRevision != revision {
		t.Fatalf("service enablement event = %#v, visible=%t", event, ok)
	}
}

func TestServiceResourceProjectionUsesTheDeclaredResourceType(t *testing.T) {
	serviceID, _ := identity.Generate("svc")
	revision, generation := int64(4), int64(2)
	event, ok := projectPublicEvent(storedPublicEvent{
		source: "resource", sequence: 1, committedAtUS: time.Now().UnixMicro(),
		directServiceID:   sql.NullString{String: serviceID, Valid: true},
		resourceType:      sql.NullString{String: "binding", Valid: true},
		resourceID:        sql.NullString{String: "bnd_declared", Valid: true},
		resourceRevision:  sql.NullInt64{Int64: revision, Valid: true},
		serviceGeneration: sql.NullInt64{Int64: generation, Valid: true},
		tombstone:         sql.NullBool{Bool: false, Valid: true},
	})
	if !ok || event.EventType != "service.resource.updated" || event.ResourceType != "binding" || event.ResourceID != "bnd_declared" {
		t.Fatalf("service resource event = %#v visible=%t", event, ok)
	}
}

func TestServiceCommandEnvelopeIncludesTargetService(t *testing.T) {
	serviceID, _ := identity.Generate("svc")
	commandID, _ := identity.Generate("cmd")
	event, ok := projectPublicEvent(storedPublicEvent{
		source: "event", sequence: 1, eventType: "service.command.accepted", schemaVersion: 1,
		committedAtUS: time.Now().UnixMicro(), actorRole: "operator", entityType: "service_command", entityID: commandID,
		targetServiceID: sql.NullString{String: serviceID, Valid: true},
	})
	if !ok || event.TargetServiceID != serviceID {
		t.Fatalf("service command envelope = %#v visible=%t", event, ok)
	}
}

func TestCohortReplacementRejectsInvalidMemberAtomically(t *testing.T) {
	room := newRoomFixture(t)
	firstAgent, _, err := room.repo.FindOrCreateAgent(room.ctx,
		AgentSubject{Namespace: "fixture/local", Value: "first-agent"}, "First agent", "")
	if err != nil {
		t.Fatal(err)
	}
	secondAgent, _, err := room.repo.FindOrCreateAgent(room.ctx,
		AgentSubject{Namespace: "fixture/local", Value: "second-agent"}, "Second agent", "")
	if err != nil {
		t.Fatal(err)
	}
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "only-channel-key", "only-channel", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.SetChannelCohort(room.ctx, room.actor, channel.ID, channel.Revision,
		[]string{firstAgent.ID, "mem_missing", secondAgent.ID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("invalid cohort member = %v", err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM channel_cohort_members WHERE channel_id = ?", 0, channel.ID)
	unchanged, err := room.repo.GetChannel(room.ctx, channel.ID)
	if err != nil || unchanged.Revision != channel.Revision {
		t.Fatalf("invalid cohort replacement partially advanced revision: %#v, %v", unchanged, err)
	}
}

func TestDurableSnapshotAndInclusiveBackwardPagination(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "snapshot-key", "snapshot", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.UpdateInstruction(room.ctx, room.actor, channel.ID, 0, "Current instruction"); err != nil {
		t.Fatal(err)
	}
	first := mustSend(t, room, basicMessageRequest(room, "backward-1", []string{room.boot.Human.ID}))
	second := mustSend(t, room, basicMessageRequest(room, "backward-2", []string{room.boot.Human.ID}))
	third := mustSend(t, room, basicMessageRequest(room, "backward-3", []string{room.boot.Human.ID}))
	nowUS := room.clock.Now().UnixMicro()
	if _, err := room.store.DB().Exec(`INSERT INTO plugin_enablements(
plugin_id, component_kind, service_id, enabled, config_path,
approved_registration_path, approved_registration_revision, revision,
created_at_us, updated_at_us, disabled_at_us
) VALUES('fixture.service', 'service', 'svc_00000000000000000000000000', 1,
NULL, '/fixture/manifest.json', 1, 1, ?, ?, NULL)`, nowUS, nowUS); err != nil {
		t.Fatal(err)
	}

	snapshot, err := room.repo.ReadDurableSnapshot(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var watermark int64
	if err := room.store.DB().QueryRow("SELECT max(sequence) FROM durable_events").Scan(&watermark); err != nil {
		t.Fatal(err)
	}
	if snapshot.ProjectID != testProjectID || snapshot.ThroughSequence != watermark ||
		len(snapshot.Members) == 0 || len(snapshot.Channels) != 2 || len(snapshot.Cohorts) != 2 ||
		len(snapshot.Instructions) != 1 || snapshot.Instructions[0].Text != "Current instruction" ||
		len(snapshot.EnabledServices) != 1 || snapshot.EnabledServices[0].PluginID != "fixture.service" {
		t.Fatalf("durable snapshot = %#v", snapshot)
	}

	anchor := third.Message.AcceptedSequence
	page, err := room.repo.ListMessages(room.ctx, MessageFilter{AtOrBeforeSequence: &anchor, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Messages) != 2 || page.Messages[0].ID != second.Message.ID || page.Messages[1].ID != third.Message.ID ||
		!page.HasMore || page.NextAtOrBeforeSequence == nil || *page.NextAtOrBeforeSequence != second.Message.AcceptedSequence-1 {
		t.Fatalf("backward page = %#v", page)
	}
	older, err := room.repo.ListMessages(room.ctx,
		MessageFilter{RecipientMemberID: room.boot.Human.ID, AtOrBeforeSequence: page.NextAtOrBeforeSequence, Limit: 2})
	if err != nil || len(older.Messages) != 1 || older.Messages[0].ID != first.Message.ID || older.HasMore || older.NextAtOrBeforeSequence != nil {
		t.Fatalf("older inbox page = %#v, %v", older, err)
	}
	if _, err := room.repo.ListMessages(room.ctx, MessageFilter{AfterSequenceSet: true, AtOrBeforeSequence: &anchor}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("mutually exclusive cursors = %v", err)
	}
}

func TestDurableSnapshotUsesCanonicalActiveRosterAfterDismissalAndRejoin(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "snapshot-roster")
	mustPublishReadyAgent(t, room, agent)
	check := func(memberID string, wantAgent bool) {
		t.Helper()
		snapshot, err := room.repo.ReadDurableSnapshot(room.ctx)
		if err != nil {
			t.Fatal(err)
		}
		roster, err := room.repo.ListMembers(room.ctx)
		if err != nil || !reflect.DeepEqual(snapshot.Members, roster) {
			t.Fatalf("snapshot/roster drift: snapshot=%#v roster=%#v err=%v", snapshot.Members, roster, err)
		}
		found := false
		for _, member := range snapshot.Members {
			if member.Membership != MemberActive {
				t.Fatalf("inactive member leaked into snapshot: %#v", member)
			}
			current, err := room.repo.GetMember(room.ctx, member.ID)
			if err != nil || !reflect.DeepEqual(member, current) {
				t.Fatalf("snapshot/get drift: snapshot=%#v current=%#v err=%v", member, current, err)
			}
			found = found || member.ID == memberID
		}
		if found != wantAgent {
			t.Fatalf("agent visible=%t want=%t", found, wantAgent)
		}
	}
	check(agent.Member.ID, true)
	if _, err := dismissMember(room, room.actor, agent.Member.ID); err != nil {
		t.Fatal(err)
	}
	check(agent.Member.ID, false)
	enableDismissedRejoin(t, room)
	replacement := mustRejoinAgent(t, room, "snapshot-roster", "rejoin-1")
	if replacement.Member.ID == agent.Member.ID {
		t.Fatal("rejoin revived the dismissed member")
	}
	check(agent.Member.ID, false)
	check(replacement.Member.ID, true)
}
