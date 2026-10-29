package connectorchat

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"sort"

	"github.com/4piu/agent-teamup/internal/identity"
)

type modelSnapshot struct {
	ThroughSequence       int64            `json:"through_sequence"`
	FirstPageSequence     int64            `json:"first_page_sequence"`
	ChangedSinceFirstPage bool             `json:"changed_since_first_page"`
	ChangeScope           string           `json:"change_scope"`
	Members               []map[string]any `json:"members"`
	Channels              []map[string]any `json:"channels"`
	HasMore               bool             `json:"has_more"`
	Cursor                *SnapshotCursor  `json:"cursor"`
}

type snapshotUnit struct {
	kind           string
	id             string
	document       map[string]any
	cohortMemberID string
	moreInCohort   bool
}

func validateSnapshotRequest(query SnapshotRequest) error {
	if query.Cursor == nil {
		return nil
	}
	cursor := query.Cursor
	if cursor.ThroughSequence < 0 {
		return errors.New("snapshot through_sequence cannot be negative")
	}
	switch cursor.Kind {
	case "member":
		if identity.Validate(cursor.AfterID, "mem") != nil || cursor.AfterCohortMemberID != "" {
			return errors.New("a member cursor requires a full member after_id and no cohort cursor")
		}
	case "channel":
		if identity.Validate(cursor.AfterID, "chn") != nil || cursor.AfterCohortMemberID != "" && identity.Validate(cursor.AfterCohortMemberID, "mem") != nil {
			return errors.New("a channel cursor requires a full channel after_id and optional full cohort member ID")
		}
	default:
		return errors.New("snapshot cursor kind must be member or channel")
	}
	return nil
}

// RenderSnapshotPage projects one coherent setup snapshot without changing it.
// Members precede channels, both in ID order. A channel's cohort is paged within
// that channel; member rows do not duplicate cohort lists. Instruction bodies
// become revision/byte references, never silently shortened text.
//
// Decision: an oversized progress unit is one metadata record and at most one
// cohort edge, never the whole cohort. Serves: complete, no-skip bounded reads.
// Evidence: public display metadata allows 128-byte names and 4096-byte
// descriptions; escaping can exceed an 8192-byte result even for one record.
// Alternative: a size error prevents progress; truncation loses metadata and
// generic field-offset cursors add another protocol. Cost: a pathological
// record is returned alone and whole, marked oversized with measured capacity.
func RenderSnapshotPage(snapshot map[string]any, query SnapshotRequest, p MailboxPresentation) (RenderedMailbox, error) {
	var err error
	p, err = p.resolved()
	if err != nil {
		return RenderedMailbox{}, err
	}
	if err := validateSnapshotRequest(query); err != nil {
		return RenderedMailbox{}, err
	}
	if p.MaxBytes <= 0 || p.EncodedSize == nil {
		return RenderedMailbox{}, errors.New("snapshot rendering requires a positive byte budget and output encoder")
	}
	units, sequence, err := snapshotUnits(snapshot, query.Cursor)
	if err != nil {
		return RenderedMailbox{}, err
	}
	firstSequence := sequence
	if query.Cursor != nil {
		firstSequence = query.Cursor.ThroughSequence
	}
	var best RenderedMailbox
	found := false
	start := 1
	if len(units) == 0 {
		start = 0
	}
	// The continuation shrinks at a channel boundary and disappears on the
	// final page. Evaluate every prefix, rather than stopping at the first miss.
	for count := start; count <= len(units); count++ {
		candidate, err := renderSnapshotPrefix(units[:count], count < len(units), sequence, firstSequence, p)
		if err != nil {
			return RenderedMailbox{}, err
		}
		if !candidate.Oversized {
			best, found = candidate, true
		}
	}
	if found {
		return best, nil
	}
	count := 1
	if len(units) == 0 {
		count = 0
	}
	return renderSnapshotPrefix(units[:count], count < len(units), sequence, firstSequence, p)
}

func snapshotUnits(snapshot map[string]any, cursor *SnapshotCursor) ([]snapshotUnit, int64, error) {
	var source struct {
		ThroughSequence *int64           `json:"through_sequence"`
		Members         []map[string]any `json:"members"`
		Channels        []map[string]any `json:"channels"`
		Cohorts         []struct {
			ChannelID string   `json:"channel_id"`
			MemberIDs []string `json:"member_ids"`
		} `json:"cohorts"`
		Instructions []Instruction `json:"instructions"`
	}
	if err := decodeRenderDocument(snapshot, &source); err != nil {
		return nil, 0, err
	}
	if source.ThroughSequence == nil || *source.ThroughSequence < 0 {
		return nil, 0, errors.New("Teamup snapshot omitted its durable sequence")
	}
	sort.Slice(source.Members, func(i, j int) bool { return snapshotID(source.Members[i]) < snapshotID(source.Members[j]) })
	sort.Slice(source.Channels, func(i, j int) bool { return snapshotID(source.Channels[i]) < snapshotID(source.Channels[j]) })
	cohorts := map[string][]string{}
	for _, cohort := range source.Cohorts {
		if _, exists := cohorts[cohort.ChannelID]; exists || identity.Validate(cohort.ChannelID, "chn") != nil {
			return nil, 0, errors.New("Teamup snapshot has an invalid or duplicate cohort")
		}
		ids := append([]string{}, cohort.MemberIDs...)
		sort.Strings(ids)
		for i, id := range ids {
			if identity.Validate(id, "mem") != nil || i > 0 && id == ids[i-1] {
				return nil, 0, errors.New("Teamup snapshot has an invalid or duplicate cohort member")
			}
		}
		cohorts[cohort.ChannelID] = ids
	}
	refs := map[string]any{}
	for _, instruction := range source.Instructions {
		if _, exists := refs[instruction.ChannelID]; exists || instruction.Revision < 1 || identity.Validate(instruction.ChannelID, "chn") != nil {
			return nil, 0, errors.New("Teamup snapshot has an invalid or duplicate instruction reference")
		}
		refs[instruction.ChannelID] = map[string]any{"revision": instruction.Revision, "full_bytes": len(instruction.Text)}
	}
	units := []snapshotUnit{}
	previous := ""
	for _, member := range source.Members {
		id := snapshotID(member)
		if identity.Validate(id, "mem") != nil || id == previous {
			return nil, 0, errors.New("Teamup snapshot has an invalid or duplicate member")
		}
		previous = id
		if cursor != nil && (cursor.Kind == "channel" || id <= cursor.AfterID) {
			continue
		}
		document := snapshotFields(member, []string{"id", "kind", "display_name", "description", "membership", "presence", "activity", "mail_paused", "worker", "last_online_at", "control_mode", "human_status", "profile", "revision", "authority_epoch", "created_at", "updated_at", "dismissed_at"})
		if runtime := compactRuntime(member["runtime"]); runtime != nil {
			document["runtime"] = runtime
		}
		units = append(units, snapshotUnit{kind: "member", id: id, document: document})
	}
	previous = ""
	for _, channel := range source.Channels {
		id := snapshotID(channel)
		if identity.Validate(id, "chn") != nil || id == previous {
			return nil, 0, errors.New("Teamup snapshot has an invalid or duplicate channel")
		}
		previous = id
		if cursor != nil && cursor.Kind == "channel" && (id < cursor.AfterID || id == cursor.AfterID && cursor.AfterCohortMemberID == "") {
			continue
		}
		document := snapshotFields(channel, []string{"id", "name", "description", "global", "status", "revision", "created_at", "updated_at", "archived_at"})
		document["instruction"] = refs[id]
		ids := cohorts[id]
		if len(ids) == 0 && !(cursor != nil && cursor.Kind == "channel" && id == cursor.AfterID && cursor.AfterCohortMemberID != "") {
			units = append(units, snapshotUnit{kind: "channel", id: id, document: document})
		}
		for i, memberID := range ids {
			if cursor != nil && cursor.Kind == "channel" && id == cursor.AfterID && memberID <= cursor.AfterCohortMemberID {
				continue
			}
			units = append(units, snapshotUnit{kind: "channel", id: id, document: document, cohortMemberID: memberID, moreInCohort: i < len(ids)-1})
		}
	}
	return units, *source.ThroughSequence, nil
}

func snapshotID(value map[string]any) string {
	id, _ := value["id"].(string)
	return id
}

func snapshotFields(source map[string]any, fields []string) map[string]any {
	value := make(map[string]any, len(fields))
	for _, field := range fields {
		if item, exists := source[field]; exists {
			value[field] = item
		}
	}
	return value
}

func renderSnapshotPrefix(units []snapshotUnit, more bool, sequence, firstSequence int64, p MailboxPresentation) (RenderedMailbox, error) {
	page := modelSnapshot{ThroughSequence: sequence, FirstPageSequence: firstSequence, ChangedSinceFirstPage: sequence != firstSequence, ChangeScope: "durable sequence only; live presence is observed independently on each page", Members: []map[string]any{}, Channels: []map[string]any{}, HasMore: more}
	for _, unit := range units {
		if unit.kind == "member" {
			page.Members = append(page.Members, unit.document)
			continue
		}
		var row map[string]any
		if len(page.Channels) > 0 && snapshotID(page.Channels[len(page.Channels)-1]) == unit.id {
			row = page.Channels[len(page.Channels)-1]
		} else {
			row = make(map[string]any, len(unit.document)+2)
			for field, value := range unit.document {
				row[field] = value
			}
			row["cohort_member_ids"] = []string{}
			page.Channels = append(page.Channels, row)
		}
		if unit.cohortMemberID != "" {
			row["cohort_member_ids"] = append(row["cohort_member_ids"].([]string), unit.cohortMemberID)
		}
		row["cohort_has_more"] = unit.moreInCohort
	}
	if more && len(units) > 0 {
		last := units[len(units)-1]
		page.Cursor = &SnapshotCursor{Kind: last.kind, AfterID: last.id, ThroughSequence: firstSequence}
		if last.moreInCohort {
			page.Cursor.AfterCohortMemberID = last.cohortMemberID
		}
	}
	result, err := RenderMailboxReceipt(page, p)
	result.HasMore, result.SnapshotContinuation = more, page.Cursor
	return result, err
}

type MailboxSnapshotRoom interface {
	Snapshot(context.Context) (map[string]any, error)
}

func ValidateMailboxSnapshotTool(raw []byte) error {
	if len(raw) == 0 || len(raw) > MaximumToolInputBytes {
		return errors.New("Teamup tool input must be bounded JSON")
	}
	var query SnapshotRequest
	if err := decodeOneCallInput(raw, &query); err != nil {
		return err
	}
	return validateSnapshotRequest(query)
}

func ExecuteMailboxSnapshotTool(ctx context.Context, room MailboxSnapshotRoom, raw []byte, p MailboxPresentation) (RenderedMailbox, error) {
	if err := ValidateMailboxSnapshotTool(raw); err != nil {
		return RenderedMailbox{}, err
	}
	if room == nil || p.MaxBytes <= 0 || p.EncodedSize == nil {
		return RenderedMailbox{}, errors.New("snapshot tool requires a room, byte budget and actual encoder")
	}
	var query SnapshotRequest
	_ = decodeOneCallInput(raw, &query)
	document, err := room.Snapshot(ctx)
	if err != nil {
		return RenderedMailbox{}, err
	}
	return RenderSnapshotPage(document, query, p)
}

// compactRuntime summarizes a member's runtime items for agents: model and
// effort, context use, each limit window and the branch, each with its
// observation time and historical flag. The full items (cwd, bucket IDs,
// plan, credits, sources) stay in the API. It returns nil when nothing is
// retained.
func compactRuntime(raw any) map[string]any {
	runtime, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	stamp := func(item map[string]any, fields ...string) map[string]any {
		value := map[string]any{"observed_at": item["observed_at"], "historical": item["historical"]}
		for _, field := range fields {
			if item[field] != nil {
				value[field] = item[field]
			}
		}
		return value
	}
	summary := map[string]any{}
	if model, ok := runtime["model"].(map[string]any); ok {
		summary["model"] = stamp(model, "id", "effort")
	}
	if context, ok := runtime["context"].(map[string]any); ok {
		value := stamp(context)
		used, usedOK := number(context["used_tokens"])
		window, windowOK := number(context["window_tokens"])
		if usedOK && windowOK && window > 0 {
			value["percent"] = math.Round(used / window * 100)
		} else if usedOK {
			value["used_tokens"] = context["used_tokens"]
		}
		summary["context"] = value
	}
	if windows, ok := runtime["limits"].([]any); ok && len(windows) > 0 {
		compact := make([]any, 0, len(windows))
		for _, raw := range windows {
			if window, ok := raw.(map[string]any); ok {
				compact = append(compact, stamp(window, "kind", "used_percent", "resets_at"))
			}
		}
		summary["limits"] = compact
	}
	if branch, ok := runtime["branch"].(map[string]any); ok {
		summary["branch"] = stamp(branch, "name")
	}
	if subagents, ok := runtime["subagents"].(map[string]any); ok {
		summary["subagents"] = stamp(subagents, "running")
	}
	// Null is meaningful in these two items (unknown progress, a removed title),
	// so they keep their fields even when null.
	if compaction, ok := runtime["compaction"].(map[string]any); ok {
		value := stamp(compaction)
		value["in_progress"], value["last_finished_at"] = compaction["in_progress"], compaction["last_finished_at"]
		summary["compaction"] = value
	}
	if title, ok := runtime["title"].(map[string]any); ok {
		value := stamp(title)
		value["text"], value["kind"] = title["text"], title["kind"]
		summary["title"] = value
	}
	if len(summary) == 0 {
		return nil
	}
	return summary
}

// number reads a JSON number decoded as float64 or json.Number.
func number(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	}
	return 0, false
}
