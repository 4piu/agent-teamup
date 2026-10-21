package chat

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/storage"
)

const (
	defaultPublicEventLimit = 100
	maxPublicEventLimit     = 100
)

var publicEventResources = map[string]struct {
	resourceType string
	idPrefix     string
}{
	"member.created":                  {"member", "mem"},
	"member.updated":                  {"member", "mem"},
	"member.profile.updated":          {"member", "mem"},
	"member.session.detached":         {"member", "mem"},
	"member.dismissed":                {"member", "mem"},
	"member.enrolled":                 {"member", "mem"},
	"member.delivery_fence.updated":   {"member", "mem"},
	"channel.created":                 {"channel", "chn"},
	"channel.updated":                 {"channel", "chn"},
	"channel.archived":                {"channel", "chn"},
	"channel.deleted":                 {"channel", "chn"},
	"channel.cohort.updated":          {"channel", "chn"},
	"channel.instructions.updated":    {"channel", "chn"},
	"message.accepted":                {"message", "msg"},
	"message.read_state.updated":      {"message", "msg"},
	"message.reactions.updated":       {"message", "msg"},
	"message.question_batch.updated":  {"message", "msg"},
	"message.mentions.updated":        {"message", "msg"},
	"room.instructions.updated":       {"room", "prj"},
	"room.settings.updated":           {"room", "prj"},
	"service.enablement.updated":      {"service", "svc"},
	"service.command.accepted":        {"service_command", "cmd"},
	"service.command.dispatched":      {"service_command", "cmd"},
	"service.command.succeeded":       {"service_command", "cmd"},
	"service.command.failed":          {"service_command", "cmd"},
	"service.command.outcome_unknown": {"service_command", "cmd"},
	"service.command.cancelled":       {"service_command", "cmd"},
	"service.command.cancelling":      {"service_command", "cmd"},
	"service.runtime.updated":         {"service", "svc"},
	"service.resources.reset":         {"service", "svc"},
}

// ListPublicEvents scans at most limit durable rows. Filtering advances
// ThroughSequence so callers can safely resume beyond private or unknown rows.
func (r *Repository) ListPublicEvents(ctx context.Context, afterSequence int64, limit int) (PublicEventPage, error) {
	if afterSequence < 0 {
		return PublicEventPage{}, fmt.Errorf("%w: durable cursor cannot be negative", ErrInvalidRequest)
	}
	if limit == 0 {
		limit = defaultPublicEventLimit
	}
	if limit < 1 || limit > maxPublicEventLimit {
		return PublicEventPage{}, fmt.Errorf("%w: durable event limit must be between 1 and %d", ErrInvalidRequest, maxPublicEventLimit)
	}
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return PublicEventPage{}, fmt.Errorf("begin durable event read: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	watermark, err := storage.ProjectSequenceWatermark(ctx, tx)
	if err != nil {
		return PublicEventPage{}, err
	}
	if afterSequence > watermark {
		return PublicEventPage{}, ErrCursorBeyondWatermark
	}
	floor, err := storage.ProjectSequenceFloor(ctx, tx)
	if err != nil {
		return PublicEventPage{}, err
	}
	if afterSequence < floor {
		return PublicEventPage{}, ErrCursorExpired
	}
	page := PublicEventPage{Events: []PublicDurableEvent{}, ThroughSequence: afterSequence}
	rows, err := tx.QueryContext(ctx, `SELECT source,sequence,event_type,schema_version,
e.committed_at_us, e.actor_role, e.actor_member_id, e.actor_service_id, e.affected_entity_type,
e.affected_entity_id, e.affected_revision, e.correlation_id,
b.service_id, b.represented_member_id,e.target_service_id,e.service_generation,e.lifecycle_state,
resource_type,resource_id,resource_revision,tombstone
FROM (
 SELECT 'event' source,sequence,event_type,schema_version,committed_at_us,actor_role,actor_member_id,actor_service_id,affected_entity_type,affected_entity_id,affected_revision,correlation_id,target_service_id,service_generation,lifecycle_state,NULL resource_type,NULL resource_id,NULL resource_revision,NULL tombstone FROM (SELECT * FROM durable_events WHERE sequence>? AND sequence<=? ORDER BY sequence LIMIT ?)
 UNION ALL
 SELECT 'resource',sequence,'service.resource.updated',1,updated_at_us,'service',NULL,service_id,'resource',resource_id,revision,NULL,service_id,generation,NULL,resource_type,resource_id,revision,tombstone FROM (SELECT * FROM service_resources WHERE sequence>? AND sequence<=? AND retired=0 ORDER BY sequence LIMIT ?)
) e LEFT JOIN bridge_event_attribution b ON b.event_sequence=e.sequence
ORDER BY sequence LIMIT ?`, afterSequence, watermark, limit, afterSequence, watermark, limit, limit)
	if err != nil {
		return PublicEventPage{}, fmt.Errorf("read durable events: %w", err)
	}
	rawCount := 0
	for rows.Next() {
		rawCount++
		var raw storedPublicEvent
		if err := rows.Scan(&raw.source, &raw.sequence, &raw.eventType, &raw.schemaVersion,
			&raw.committedAtUS, &raw.actorRole, &raw.actorMemberID, &raw.directServiceID, &raw.entityType,
			&raw.entityID, &raw.revision, &raw.correlationID,
			&raw.serviceID, &raw.representedMemberID, &raw.targetServiceID, &raw.serviceGeneration, &raw.lifecycleState,
			&raw.resourceType, &raw.resourceID, &raw.resourceRevision, &raw.tombstone); err != nil {
			rows.Close()
			return PublicEventPage{}, fmt.Errorf("scan durable event: %w", err)
		}
		page.ThroughSequence = raw.sequence
		if event, ok := projectPublicEvent(raw); ok {
			page.Events = append(page.Events, event)
		}
	}
	if err := closeRows(rows, "durable events"); err != nil {
		return PublicEventPage{}, err
	}
	if rawCount < limit {
		page.ThroughSequence = watermark
	}
	page.HasMore = page.ThroughSequence < watermark
	if err := tx.Commit(); err != nil {
		return PublicEventPage{}, fmt.Errorf("commit durable event read: %w", err)
	}
	return page, nil
}

type storedPublicEvent struct {
	source              string
	sequence            int64
	eventType           string
	schemaVersion       int64
	committedAtUS       int64
	actorRole           string
	actorMemberID       sql.NullString
	directServiceID     sql.NullString
	entityType          string
	entityID            string
	revision            sql.NullInt64
	correlationID       sql.NullString
	serviceID           sql.NullString
	representedMemberID sql.NullString
	targetServiceID     sql.NullString
	serviceGeneration   sql.NullInt64
	lifecycleState      sql.NullString
	resourceType        sql.NullString
	resourceID          sql.NullString
	resourceRevision    sql.NullInt64
	tombstone           sql.NullBool
}

func projectPublicEvent(raw storedPublicEvent) (PublicDurableEvent, bool) {
	if raw.source == "resource" {
		if identity.Validate(raw.directServiceID.String, "svc") != nil || !raw.resourceType.Valid || !raw.resourceID.Valid || !raw.resourceRevision.Valid || !raw.serviceGeneration.Valid || !raw.tombstone.Valid {
			return PublicDurableEvent{}, false
		}
		revision, generation, tombstone := raw.resourceRevision.Int64, raw.serviceGeneration.Int64, raw.tombstone.Bool
		return PublicDurableEvent{Sequence: raw.sequence, EventType: "service.resource.updated", CommittedAt: fromUnixMicro(raw.committedAtUS), ActorRole: "service", ActorServiceID: raw.directServiceID.String, ResourceType: raw.resourceType.String, ResourceID: raw.resourceID.String, ResourceRevision: &revision, ServiceGeneration: &generation, Tombstone: &tombstone}, true
	}
	if raw.schemaVersion != 1 || raw.sequence < 1 || raw.committedAtUS < 0 ||
		strings.HasPrefix(raw.eventType, "session.") || raw.entityType == "session" {
		return PublicDurableEvent{}, false
	}
	resource, ok := publicEventResources[raw.eventType]
	if !ok || raw.entityType != resource.resourceType || identity.Validate(raw.entityID, resource.idPrefix) != nil {
		return PublicDurableEvent{}, false
	}
	if raw.directServiceID.Valid {
		if raw.actorRole != "service" || raw.actorMemberID.Valid ||
			raw.serviceID.Valid || raw.representedMemberID.Valid ||
			identity.Validate(raw.directServiceID.String, "svc") != nil {
			return PublicDurableEvent{}, false
		}
	} else if raw.serviceID.Valid || raw.representedMemberID.Valid {
		if !raw.serviceID.Valid || !raw.representedMemberID.Valid ||
			identity.Validate(raw.serviceID.String, "svc") != nil ||
			identity.Validate(raw.representedMemberID.String, "mem") != nil {
			return PublicDurableEvent{}, false
		}
	} else {
		switch raw.actorRole {
		case "system":
			if raw.actorMemberID.Valid {
				return PublicDurableEvent{}, false
			}
		case "operator":
			if raw.actorMemberID.Valid && identity.Validate(raw.actorMemberID.String, "mem") != nil {
				return PublicDurableEvent{}, false
			}
		case "agent":
			if !raw.actorMemberID.Valid || identity.Validate(raw.actorMemberID.String, "mem") != nil {
				return PublicDurableEvent{}, false
			}
		default:
			return PublicDurableEvent{}, false
		}
	}
	if raw.correlationID.Valid && (!utf8.ValidString(raw.correlationID.String) || len(raw.correlationID.String) > 256) {
		return PublicDurableEvent{}, false
	}
	event := PublicDurableEvent{
		Sequence: raw.sequence, EventType: raw.eventType,
		CommittedAt: fromUnixMicro(raw.committedAtUS), ActorRole: raw.actorRole,
		ResourceType: resource.resourceType, ResourceID: raw.entityID,
	}
	if raw.actorMemberID.Valid {
		event.ActorMemberID = raw.actorMemberID.String
	}
	if raw.serviceID.Valid {
		event.ActorRole = "service"
		event.ActorMemberID = ""
		event.ActorServiceID = raw.serviceID.String
		event.RepresentedMemberID = raw.representedMemberID.String
	}
	if raw.directServiceID.Valid {
		event.ActorServiceID = raw.directServiceID.String
	}
	if raw.revision.Valid {
		revision := raw.revision.Int64
		event.ResourceRevision = &revision
	}
	if raw.correlationID.Valid {
		event.CorrelationID = raw.correlationID.String
	}
	if raw.targetServiceID.Valid {
		event.TargetServiceID = raw.targetServiceID.String
	}
	if raw.serviceGeneration.Valid {
		value := raw.serviceGeneration.Int64
		event.ServiceGeneration = &value
	}
	if raw.lifecycleState.Valid {
		event.LifecycleState = raw.lifecycleState.String
	}
	return event, true
}
