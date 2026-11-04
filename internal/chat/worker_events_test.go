package chat

import (
	"database/sql"
	"testing"
)

func TestWorkerEventProjectionAndVisibility(t *testing.T) {
	for _, name := range []string{"host.updated", "worker.state", "worker.command"} {
		t.Run(name, func(t *testing.T) {
			kind, id := "member", "mem_00000000000000000000000000"
			if name == "host.updated" {
				kind, id = "host", "svc_00000000000000000000000000"
			}
			raw := storedPublicEvent{source: "event", sequence: 1, schemaVersion: 1, eventType: name, actorRole: "system", entityType: kind, entityID: id, committedAtUS: 1}
			event, ok := projectPublicEvent(raw)
			if !ok || event.ResourceID != id || event.ResourceType != kind {
				t.Fatalf("event filtered or wrong envelope: %+v, %v", event, ok)
			}
			for _, member := range []string{"", "mem_10000000000000000000000000", "mem_20000000000000000000000000"} {
				if !visibleTo(member, event) {
					t.Errorf("hint hidden from member %q", member)
				}
			}
			if got := visibleToService(event); got != (name != "host.updated") {
				t.Errorf("service visibility=%v", got)
			}
			raw.entityType = "service"
			if _, ok := projectPublicEvent(raw); ok {
				t.Error("old service envelope accepted")
			}
		})
	}
	if visibleToService(PublicDurableEvent{EventType: "worker.command", TargetMemberID: "mem_00000000000000000000000000"}) {
		t.Fatal("member-targeted event leaked to a service")
	}
	// Host-directed work keeps its routing fields on the projected hint.
	event, ok := projectPublicEvent(storedPublicEvent{source: "event", sequence: 1, schemaVersion: 1, eventType: "worker.command", actorRole: "system", entityType: "member", entityID: "mem_00000000000000000000000000", committedAtUS: 1, correlationID: sql.NullString{String: "cmd_00000000000000000000000000", Valid: true}, targetServiceID: sql.NullString{String: "svc_00000000000000000000000000", Valid: true}})
	if !ok || event.TargetServiceID != "svc_00000000000000000000000000" || event.CorrelationID != "cmd_00000000000000000000000000" || !visibleToService(event) {
		t.Fatalf("host command routing lost: %+v, %v", event, ok)
	}
}

func TestP6ServiceEventsAreHiddenFromAgents(t *testing.T) {
	for _, kind := range []string{"service.enablement.updated", "service.runtime.updated", "service.resources.reset", "service.resource.updated", "service.command.accepted", "service.command.dispatched", "service.command.succeeded", "service.command.failed", "service.command.outcome_unknown"} {
		if (EventViewer{MemberID: "mem_00000000000000000000000000", Kind: ViewerAgent}).sees(PublicDurableEvent{EventType: kind}) {
			t.Errorf("agent saw %s", kind)
		}
	}
}

func TestP6ServiceEventsReachPeopleAndServices(t *testing.T) {
	for _, kind := range []ViewerKind{ViewerPerson, ViewerService} {
		for _, member := range []string{"", "mem_00000000000000000000000000"} {
			for _, event := range []string{"service.enablement.updated", "service.runtime.updated", "service.resources.reset", "service.resource.updated", "service.command.accepted", "service.command.dispatched", "service.command.failed", "service.command.outcome_unknown", "service.command.succeeded"} {
				if !(EventViewer{MemberID: member, Kind: kind}).sees(PublicDurableEvent{EventType: event}) {
					t.Errorf("kind=%v member=%s event=%s hidden", kind, member, event)
				}
			}
		}
	}
}

func TestHostCandidatesRequestedReachesOnlyItsHost(t *testing.T) {
	host, other := "svc_00000000000000000000000000", "svc_10000000000000000000000000"
	event, ok := projectPublicEvent(storedPublicEvent{source: "event", sequence: 1, schemaVersion: 1, eventType: "host.candidates_requested", actorRole: "system", entityType: "host", entityID: host, committedAtUS: 1, targetServiceID: sql.NullString{String: host, Valid: true}})
	if !ok {
		t.Fatal("event filtered")
	}
	for viewer, want := range map[EventViewer]bool{
		{Kind: ViewerService, ServiceID: host}:  true,
		{Kind: ViewerService, ServiceID: other}: false,
		{Kind: ViewerService}:                   false,
		{Kind: ViewerPerson}:                    false,
		{Kind: ViewerAgent, MemberID: "mem_1"}:  false,
	} {
		if got := viewer.sees(event); got != want {
			t.Errorf("%+v sees=%v, want %v", viewer, got, want)
		}
	}
}
