package chat

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/identity"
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
	"member.restored":                 {"member", "mem"},
	"channel.created":                 {"channel", "chn"},
	"channel.updated":                 {"channel", "chn"},
	"channel.archived":                {"channel", "chn"},
	"channel.cohort.updated":          {"channel", "chn"},
	"channel.instructions.updated":    {"channel", "chn"},
	"message.accepted":                {"message", "msg"},
	"delivery.created":                {"delivery", "del"},
	"delivery.executing":              {"delivery", "del"},
	"delivery.succeeded":              {"delivery", "del"},
	"delivery.failed":                 {"delivery", "del"},
	"delivery.outcome_unknown":        {"delivery", "del"},
	"delivery.cancelled":              {"delivery", "del"},
	"service.enablement.updated":      {"service", "svc"},
	"service.command.accepted":        {"service_command", "cmd"},
	"service.command.dispatched":      {"service_command", "cmd"},
	"service.command.succeeded":       {"service_command", "cmd"},
	"service.command.failed":          {"service_command", "cmd"},
	"service.command.outcome_unknown": {"service_command", "cmd"},
	"service.command.cancelled":       {"service_command", "cmd"},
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
	var watermark int64
	if err := tx.QueryRowContext(ctx, "SELECT coalesce(max(sequence), 0) FROM durable_events").Scan(&watermark); err != nil {
		return PublicEventPage{}, fmt.Errorf("read durable event watermark: %w", err)
	}
	if afterSequence > watermark {
		return PublicEventPage{}, ErrCursorBeyondWatermark
	}
	page := PublicEventPage{Events: []PublicDurableEvent{}, ThroughSequence: afterSequence}
	rows, err := tx.QueryContext(ctx, `SELECT sequence, event_type, schema_version,
committed_at_us, actor_role, actor_member_id, affected_entity_type,
affected_entity_id, affected_revision, correlation_id
FROM durable_events WHERE sequence > ? AND sequence <= ? ORDER BY sequence LIMIT ?`, afterSequence, watermark, limit)
	if err != nil {
		return PublicEventPage{}, fmt.Errorf("read durable events: %w", err)
	}
	for rows.Next() {
		var raw storedPublicEvent
		if err := rows.Scan(&raw.sequence, &raw.eventType, &raw.schemaVersion,
			&raw.committedAtUS, &raw.actorRole, &raw.actorMemberID, &raw.entityType,
			&raw.entityID, &raw.revision, &raw.correlationID); err != nil {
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
	page.HasMore = page.ThroughSequence < watermark
	if err := tx.Commit(); err != nil {
		return PublicEventPage{}, fmt.Errorf("commit durable event read: %w", err)
	}
	return page, nil
}

type storedPublicEvent struct {
	sequence      int64
	eventType     string
	schemaVersion int64
	committedAtUS int64
	actorRole     string
	actorMemberID sql.NullString
	entityType    string
	entityID      string
	revision      sql.NullInt64
	correlationID sql.NullString
}

func projectPublicEvent(raw storedPublicEvent) (PublicDurableEvent, bool) {
	if raw.schemaVersion != 1 || raw.sequence < 1 || raw.committedAtUS < 0 ||
		strings.HasPrefix(raw.eventType, "session.") || raw.entityType == "session" {
		return PublicDurableEvent{}, false
	}
	resource, ok := publicEventResources[raw.eventType]
	if !ok || raw.entityType != resource.resourceType || identity.Validate(raw.entityID, resource.idPrefix) != nil {
		return PublicDurableEvent{}, false
	}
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
	if raw.revision.Valid {
		revision := raw.revision.Int64
		event.ResourceRevision = &revision
	}
	if raw.correlationID.Valid {
		event.CorrelationID = raw.correlationID.String
	}
	return event, true
}
