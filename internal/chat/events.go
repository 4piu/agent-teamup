package chat

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/storage"
	"github.com/4piu/agent-teamup/protocol/eventtypes"
)

const (
	defaultPublicEventLimit = 100
	maxPublicEventLimit     = 100
)

// PublicEventBounds returns the current retained floor and committed high
// watermark from one read transaction.
func (r *Repository) PublicEventBounds(ctx context.Context) (int64, int64, error) {
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback() //nolint:errcheck
	watermark, err := storage.ProjectSequenceWatermark(ctx, tx)
	if err != nil {
		return 0, 0, err
	}
	floor, err := storage.ProjectSequenceFloor(ctx, tx)
	if err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return floor, watermark, nil
}

// ListPublicEvents scans at most limit durable rows. Filtering advances
// ThroughSequence so callers can safely resume beyond private or unknown rows.
func (r *Repository) ListPublicEvents(ctx context.Context, viewer EventViewer, afterSequence int64, limit int) (PublicEventPage, error) {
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
b.service_id, b.represented_member_id,e.target_service_id,e.target_member_id,e.lifecycle_state,
resource_type,resource_id,resource_revision,tombstone,
CASE WHEN e.affected_entity_type='message' THEN EXISTS(
 SELECT 1 FROM messages vm JOIN channels vc ON vc.channel_id=vm.channel_id
 WHERE vm.message_id=e.affected_entity_id AND vc.status='active'
 AND (viewer.kind='human' OR vc.is_global=1
 OR EXISTS(SELECT 1 FROM message_recipients vr WHERE vr.message_id=vm.message_id AND vr.recipient_member_id=?)
 OR EXISTS(SELECT 1 FROM channel_cohort_members cm WHERE cm.channel_id=vc.channel_id AND cm.member_id=?)))
WHEN e.event_type='channel.instructions.updated' THEN EXISTS(
 SELECT 1 FROM channels vc WHERE vc.channel_id=e.affected_entity_id AND vc.status='active'
 AND (viewer.kind='human' OR vc.is_global=1 OR EXISTS(SELECT 1 FROM channel_cohort_members cm WHERE cm.channel_id=vc.channel_id AND cm.member_id=?)))
ELSE 1 END,
EXISTS(SELECT 1 FROM message_recipients ar WHERE ar.message_id=e.affected_entity_id AND ar.recipient_member_id=?),
(e.event_type NOT IN ('channel.deleted','message.bookmark.updated') AND EXISTS(SELECT 1 FROM channel_deletions cd WHERE
(e.affected_entity_type='channel' AND e.affected_entity_id=cd.channel_id) OR
(e.affected_entity_type='message' AND EXISTS(SELECT 1 FROM messages dm WHERE dm.message_id=e.affected_entity_id AND dm.channel_id=cd.channel_id))))
FROM (
 SELECT 'event' source,sequence,event_type,schema_version,committed_at_us,actor_role,actor_member_id,actor_service_id,affected_entity_type,affected_entity_id,affected_revision,correlation_id,target_service_id,target_member_id,lifecycle_state,NULL resource_type,NULL resource_id,NULL resource_revision,NULL tombstone FROM (SELECT * FROM durable_events WHERE sequence>? AND sequence<=? ORDER BY sequence LIMIT ?)
 UNION ALL
 SELECT 'resource',sequence,'service.resource.updated',1,updated_at_us,'service',NULL,service_id,'resource',resource_id,revision,NULL,service_id,NULL,NULL,resource_type,resource_id,revision,tombstone FROM (SELECT * FROM service_resources WHERE sequence>? AND sequence<=? AND retired=0 ORDER BY sequence LIMIT ?)
) e LEFT JOIN bridge_event_attribution b ON b.event_sequence=e.sequence
LEFT JOIN members viewer ON viewer.member_id=?
ORDER BY sequence LIMIT ?`, viewer.MemberID, viewer.MemberID, viewer.MemberID, viewer.MemberID, afterSequence, watermark, limit, afterSequence, watermark, limit, viewer.MemberID, limit)
	if err != nil {
		return PublicEventPage{}, fmt.Errorf("read durable events: %w", err)
	}
	rawCount := 0
	for rows.Next() {
		rawCount++
		var raw storedPublicEvent
		var memberVisible bool
		var addressed bool
		var deleted bool
		if err := rows.Scan(&raw.source, &raw.sequence, &raw.eventType, &raw.schemaVersion,
			&raw.committedAtUS, &raw.actorRole, &raw.actorMemberID, &raw.directServiceID, &raw.entityType,
			&raw.entityID, &raw.revision, &raw.correlationID,
			&raw.serviceID, &raw.representedMemberID, &raw.targetServiceID, &raw.targetMemberID, &raw.lifecycleState,
			&raw.resourceType, &raw.resourceID, &raw.resourceRevision, &raw.tombstone, &memberVisible, &addressed, &deleted); err != nil {
			rows.Close()
			return PublicEventPage{}, fmt.Errorf("scan durable event: %w", err)
		}
		page.ThroughSequence = raw.sequence
		if event, ok := projectPublicEvent(raw); ok && !deleted {
			event.memberVisible = memberVisible
			if viewer.MemberID != "" && viewer.Kind != ViewerService && event.ResourceType == "message" {
				v := addressed
				event.Addressed = &v
			}
			if viewer.sees(event) {
				page.Events = append(page.Events, event)
			}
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
	targetMemberID      sql.NullString
	lifecycleState      sql.NullString
	resourceType        sql.NullString
	resourceID          sql.NullString
	resourceRevision    sql.NullInt64
	tombstone           sql.NullBool
}

func projectPublicEvent(raw storedPublicEvent) (PublicDurableEvent, bool) {
	if raw.source == "resource" {
		resource, registered := eventtypes.ResourceFor("service.resource.updated")
		if !registered || !resource.VariableType {
			return PublicDurableEvent{}, false
		}
		if identity.Validate(raw.directServiceID.String, "svc") != nil || !raw.resourceType.Valid || !raw.resourceID.Valid || !raw.resourceRevision.Valid || !raw.tombstone.Valid {
			return PublicDurableEvent{}, false
		}
		revision, tombstone := raw.resourceRevision.Int64, raw.tombstone.Bool
		return PublicDurableEvent{Sequence: raw.sequence, EventType: "service.resource.updated", CommittedAt: fromUnixMicro(raw.committedAtUS), ActorRole: "service", ActorServiceID: raw.directServiceID.String, ResourceType: raw.resourceType.String, ResourceID: raw.resourceID.String, ResourceRevision: &revision, Tombstone: &tombstone}, true
	}
	if raw.schemaVersion != 1 || raw.sequence < 1 || raw.committedAtUS < 0 ||
		strings.HasPrefix(raw.eventType, "session.") || raw.entityType == "session" {
		return PublicDurableEvent{}, false
	}
	resource, ok := eventtypes.ResourceFor(raw.eventType)
	if !ok || resource.VariableType || raw.entityType != resource.Type || identity.Validate(raw.entityID, resource.IDPrefix) != nil {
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
		ResourceType: resource.Type, ResourceID: raw.entityID,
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
	if raw.targetMemberID.Valid {
		event.TargetMemberID = raw.targetMemberID.String
	}
	if raw.lifecycleState.Valid {
		event.LifecycleState = raw.lifecycleState.String
	}
	return event, true
}

// sees is the one rule for who may read a projected event.
func (v EventViewer) sees(event PublicDurableEvent) bool {
	switch event.EventType {
	case bookmarkUpdatedEvent:
		return v.Kind != ViewerService && v.MemberID != "" && v.MemberID == event.TargetMemberID
	case "service.enablement.updated", "service.runtime.updated", "service.resources.reset", "service.resource.updated":
		return v.Kind != ViewerAgent
	}
	if strings.HasPrefix(event.EventType, "service.command.") {
		return v.Kind != ViewerAgent
	}
	if event.EventType == "host.candidates_requested" {
		return v.Kind == ViewerService && v.ServiceID != "" && v.ServiceID == event.TargetServiceID
	}
	if v.Kind == ViewerService {
		return visibleToService(event)
	}
	return visibleTo(v.MemberID, event)
}

// visibleTo is the rule for a member (or an operator with no member, whose
// memberID is empty): an event addressed to a member goes to that member only.
func visibleTo(memberID string, event PublicDurableEvent) bool {
	if event.TargetMemberID != "" && event.TargetMemberID != memberID {
		return false
	}
	if memberID != "" && (event.ResourceType == "message" || event.EventType == "channel.instructions.updated") {
		return event.memberVisible
	}
	return true
}

// Host presence/capability hints are for member displays. Services continue to
// receive worker.command hints through the existing target-service routing.
func visibleToService(event PublicDurableEvent) bool {
	return event.TargetMemberID == "" && event.EventType != "host.updated"
}
