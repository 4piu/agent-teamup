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
