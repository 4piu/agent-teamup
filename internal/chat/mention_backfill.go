package chat

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
)

// ErrBackfillPreviewChanged refuses a dry-run page whose full candidate set
// no longer has the digest of the preview's first page; the preview restarts.
var ErrBackfillPreviewChanged = errors.New("the backfill preview changed; restart it from the first page")

// ErrBackfillDigestMismatch refuses an apply whose recomputed candidate set
// is not the one the owner approved; nothing is written.
var ErrBackfillDigestMismatch = errors.New("the backfill candidates no longer match the approved digest")

// BackfillRule maps old @Token text to a member. A rule either names a token
// (optionally only in messages created before a time) and its member, or
// sets CurrentNames to map every exact current display name.
type BackfillRule struct {
	ID           string     `json:"id"`
	Token        string     `json:"token,omitempty"`
	Before       *time.Time `json:"before,omitempty"`
	MemberID     string     `json:"member_id,omitempty"`
	CurrentNames bool       `json:"current_names,omitempty"`
}

// BackfillRequest is one dry-run page or one apply. ThroughSequence is the
// immutable cutoff; a dry run's first page may omit it to use the latest.
type BackfillRequest struct {
	Mode            string
	Mapping         []BackfillRule
	ThroughSequence *int64
	ExpectedDigest  string
	Cursor          string
	Limit           int
	IdempotencyKey  string
}

type BackfillCompetitor struct {
	RuleID   string `json:"rule_id"`
	TargetID string `json:"target_id"`
}

// BackfillItem is one span of the preview: a candidate to link, an @Token no
// rule matched, or a span several targets claim, which is never applied.
type BackfillItem struct {
	Kind             string               `json:"kind"`
	MessageID        string               `json:"message_id"`
	AcceptedSequence int64                `json:"accepted_sequence"`
	Start            int                  `json:"start"`
	Length           int                  `json:"length"`
	Text             string               `json:"text"`
	RuleID           *string              `json:"rule_id"`
	TargetID         *string              `json:"target_id"`
	Competing        []BackfillCompetitor `json:"competing"`
}

type BackfillTotals struct {
	Candidates int `json:"candidates"`
	Unmatched  int `json:"unmatched"`
	Ambiguous  int `json:"ambiguous"`
}

// BackfillPreview is one dry-run page. Every page carries the digest and
// totals of the complete set, so no page is a truncated view.
type BackfillPreview struct {
	ThroughSequence int64          `json:"through_sequence"`
	Digest          string         `json:"digest"`
	Totals          BackfillTotals `json:"totals"`
	Items           []BackfillItem `json:"items"`
	NextCursor      *string        `json:"next_cursor"`
}

// BackfillApplyResult holds counts and the digest, never message IDs, so a
// later channel purge leaves no dangling reference in the ledger.
type BackfillApplyResult struct {
	ThroughSequence int64  `json:"through_sequence"`
	Digest          string `json:"digest"`
	AppliedSpans    int    `json:"applied_spans"`
	ChangedMessages int    `json:"changed_messages"`
}

// validateBackfillMapping checks the rules' shape; their members must exist.
func validateBackfillMapping(ctx context.Context, database queryer, mapping []BackfillRule) error {
	if len(mapping) == 0 {
		return fmt.Errorf("%w: the mapping needs at least one rule", ErrInvalidRequest)
	}
	seen := make(map[string]bool, len(mapping))
	for index, rule := range mapping {
		name := fmt.Sprintf("rule %d", index+1)
		if rule.ID == "" || seen[rule.ID] {
			return fmt.Errorf("%w: %s needs a unique, non-empty id", ErrInvalidRequest, name)
		}
		seen[rule.ID] = true
		if rule.CurrentNames {
			if rule.Token != "" || rule.MemberID != "" || rule.Before != nil {
				return fmt.Errorf("%w: rule %q sets current_names, so it takes no token, member_id or before", ErrInvalidRequest, rule.ID)
			}
			continue
		}
		if len([]rune(rule.Token)) < 2 || !strings.HasPrefix(rule.Token, "@") {
			return fmt.Errorf("%w: rule %q needs a token of @ and a name", ErrInvalidRequest, rule.ID)
		}
		if identity.Validate(rule.MemberID, "mem") != nil {
			return fmt.Errorf("%w: rule %q needs a full mem_ member_id", ErrInvalidRequest, rule.ID)
		}
		var exists int
		if err := database.QueryRowContext(ctx, "SELECT 1 FROM members WHERE member_id = ? AND kind<>'system'", rule.MemberID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: rule %q names no existing member", ErrInvalidRequest, rule.ID)
		} else if err != nil {
			return fmt.Errorf("validate backfill rule: %w", err)
		}
	}
	return nil
}

// backfillMatch is one rule's claim on a span.
type backfillMatch struct {
	rule, target string
	length       int
}

// isNameRune is a character that continues a name, so a match must not be
// followed by one.
func isNameRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-'
}

// codeMask marks the code points inside fenced (``` lines) and inline
// (matching backtick runs) code, which the scan skips.
func codeMask(text []rune) []bool {
	mask := make([]bool, len(text))
	lineStart, fenced := true, false
	for index := 0; index < len(text); {
		if lineStart {
			at := index
			for at < len(text) && (text[at] == ' ' || text[at] == '\t') {
				at++
			}
			if at+2 < len(text) && text[at] == '`' && text[at+1] == '`' && text[at+2] == '`' {
				fenced = !fenced
				for index < len(text) && text[index] != '\n' {
					mask[index] = true
					index++
				}
				continue
			}
		}
		lineStart = text[index] == '\n'
		if fenced {
			mask[index] = true
			index++
			continue
		}
		if text[index] != '`' {
			index++
			continue
		}
		run := 0
		for index+run < len(text) && text[index+run] == '`' {
			run++
		}
		closing := -1
		for at := index + run; at+run <= len(text); at++ {
			if string(text[at:at+run]) == strings.Repeat("`", run) && (at+run == len(text) || text[at+run] != '`') && text[at-1] != '`' {
				closing = at
				break
			}
		}
		if closing < 0 {
			index += run
			continue
		}
		for at := index; at < closing+run; at++ {
			mask[at] = true
		}
		// The closing run ends mid-line, whatever lines the span crossed.
		lineStart = false
		index = closing + run
	}
	return mask
}

type backfillMember struct{ id, name string }

// scanBackfillMessage lists one message's preview items in text order.
func scanBackfillMessage(id string, sequence int64, created time.Time, text string, mapping []BackfillRule, members []backfillMember) []BackfillItem {
	runes := []rune(text)
	mask := codeMask(runes)
	matchesAt := func(at int, token string) (int, bool) {
		want := []rune(token)
		end := at + len(want)
		if end > len(runes) || string(runes[at:end]) != token {
			return 0, false
		}
		if end < len(runes) && isNameRune(runes[end]) {
			return 0, false
		}
		for position := at; position < end; position++ {
			if mask[position] {
				return 0, false
			}
		}
		return len(want), true
	}
	var items []BackfillItem
	for at := 0; at < len(runes); at++ {
		if runes[at] != '@' || mask[at] || at > 0 && isNameRune(runes[at-1]) {
			continue
		}
		var matches []backfillMatch
		for _, rule := range mapping {
			if rule.CurrentNames {
				for _, member := range members {
					if length, ok := matchesAt(at, "@"+member.name); ok {
						matches = append(matches, backfillMatch{rule: rule.ID, target: member.id, length: length})
					}
				}
				continue
			}
			if rule.Before != nil && !created.Before(*rule.Before) {
				continue
			}
			if length, ok := matchesAt(at, rule.Token); ok {
				matches = append(matches, backfillMatch{rule: rule.ID, target: rule.MemberID, length: length})
			}
		}
		item := BackfillItem{MessageID: id, AcceptedSequence: sequence, Start: at}
		if len(matches) == 0 {
			end := at + 1
			for end < len(runes) && isNameRune(runes[end]) && !mask[end] {
				end++
			}
			if end == at+1 {
				continue
			}
			item.Kind, item.Length, item.Text = "unmatched", end-at, string(runes[at:end])
			items = append(items, item)
			at = end - 1
			continue
		}
		// ambiguous: the token resolves to more than one distinct target.
		// Matches naming one member take the longest span, from the first
		// rule that matched it.
		longest, chosen := 0, 0
		agreed := true
		for index, match := range matches {
			if match.length > longest {
				longest, chosen = match.length, index
			}
			if match.target != matches[0].target {
				agreed = false
			}
		}
		item.Length, item.Text = longest, string(runes[at:at+longest])
		if agreed {
			rule, target := matches[chosen].rule, matches[chosen].target
			item.Kind, item.RuleID, item.TargetID = "candidate", &rule, &target
		} else {
			item.Kind = "ambiguous"
			for _, match := range matches {
				item.Competing = append(item.Competing, BackfillCompetitor{RuleID: match.rule, TargetID: match.target})
			}
		}
		items = append(items, item)
		at += longest - 1
	}
	return items
}

// computeBackfill scans every message accepted at or before through that
// has no annotations yet, and returns the complete item list and its digest.
func computeBackfill(ctx context.Context, database queryer, mapping []BackfillRule, through int64) ([]BackfillItem, string, error) {
	rows, err := database.QueryContext(ctx, "SELECT member_id, display_name FROM members WHERE kind<>'system' ORDER BY member_id")
	if err != nil {
		return nil, "", fmt.Errorf("read members for backfill: %w", err)
	}
	var members []backfillMember
	for rows.Next() {
		var member backfillMember
		if err := rows.Scan(&member.id, &member.name); err != nil {
			rows.Close()
			return nil, "", fmt.Errorf("scan member for backfill: %w", err)
		}
		members = append(members, member)
	}
	if err := rows.Close(); err != nil {
		return nil, "", err
	}
	predicate, _ := readableChannelSQL("c", EventViewer{})
	rows, err = database.QueryContext(ctx, `SELECT m.message_id, m.accepted_sequence, m.created_at_us, m.content_text
FROM messages m JOIN channels c ON c.channel_id=m.channel_id WHERE `+predicate+` AND m.accepted_sequence <= ?
AND NOT EXISTS (SELECT 1 FROM message_mentions mm WHERE mm.message_id = m.message_id)
ORDER BY m.accepted_sequence`, through)
	if err != nil {
		return nil, "", fmt.Errorf("read messages for backfill: %w", err)
	}
	defer rows.Close()
	items := []BackfillItem{}
	for rows.Next() {
		var id, text string
		var sequence, created int64
		if err := rows.Scan(&id, &sequence, &created, &text); err != nil {
			return nil, "", fmt.Errorf("scan message for backfill: %w", err)
		}
		items = append(items, scanBackfillMessage(id, sequence, fromUnixMicro(created), text, mapping, members)...)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("read messages for backfill: %w", err)
	}
	encoded, err := json.Marshal(map[string]any{"through_sequence": through, "mapping": mapping, "items": items})
	if err != nil {
		return nil, "", err
	}
	digest := sha256.Sum256(encoded)
	return items, hex.EncodeToString(digest[:]), nil
}

func backfillTotals(items []BackfillItem) BackfillTotals {
	var totals BackfillTotals
	for _, item := range items {
		switch item.Kind {
		case "candidate":
			totals.Candidates++
		case "unmatched":
			totals.Unmatched++
		default:
			totals.Ambiguous++
		}
	}
	return totals
}

// backfillCursor is an opaque position after one item.
func backfillCursor(item BackfillItem) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(item.AcceptedSequence, 10) + ":" + strconv.Itoa(item.Start)))
}

func parseBackfillCursor(cursor string) (int64, int, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, 0, err
	}
	sequence, start, found := strings.Cut(string(raw), ":")
	if !found {
		return 0, 0, errors.New("malformed cursor")
	}
	parsedSequence, err := strconv.ParseInt(sequence, 10, 64)
	if err != nil {
		return 0, 0, err
	}
	parsedStart, err := strconv.Atoi(start)
	return parsedSequence, parsedStart, err
}

// backfillScope keys the apply ledger: the room has one operator, and each
// CLI run opens a new session, so a replay must not depend on the session.
const backfillScope = "operator"

// PreviewMentionBackfill returns one read-only dry-run page. Every page
// recomputes the whole set; a continuation whose digest differs from the
// expected one is refused, so the owner never approves a mixed preview.
func (r *Repository) PreviewMentionBackfill(ctx context.Context, actor Actor, request BackfillRequest) (BackfillPreview, error) {
	if request.Limit == 0 {
		request.Limit = defaultHistoryLimit
	}
	if request.Limit < 1 || request.Limit > maxHistoryLimit {
		return BackfillPreview{}, fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidRequest, maxHistoryLimit)
	}
	if request.Cursor != "" && (request.ThroughSequence == nil || request.ExpectedDigest == "") {
		return BackfillPreview{}, fmt.Errorf("%w: a continuation page sends through_sequence, expected_digest and cursor", ErrInvalidRequest)
	}
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return BackfillPreview{}, err
	}
	defer tx.Rollback()
	if actor.Role != session.RoleOperator {
		return BackfillPreview{}, ErrForbidden
	}
	if err := r.authorizeRoomAdmin(ctx, tx, actor, true); err != nil {
		return BackfillPreview{}, err
	}
	if err := validateBackfillMapping(ctx, tx, request.Mapping); err != nil {
		return BackfillPreview{}, err
	}
	through, err := r.backfillThrough(ctx, tx, request.ThroughSequence)
	if err != nil {
		return BackfillPreview{}, err
	}
	items, digest, err := computeBackfill(ctx, tx, request.Mapping, through)
	if err != nil {
		return BackfillPreview{}, err
	}
	if request.ExpectedDigest != "" && request.ExpectedDigest != digest {
		return BackfillPreview{}, ErrBackfillPreviewChanged
	}
	first := 0
	if request.Cursor != "" {
		sequence, start, err := parseBackfillCursor(request.Cursor)
		if err != nil {
			return BackfillPreview{}, fmt.Errorf("%w: invalid cursor", ErrInvalidRequest)
		}
		first = sort.Search(len(items), func(index int) bool {
			item := items[index]
			return item.AcceptedSequence > sequence || item.AcceptedSequence == sequence && item.Start > start
		})
	}
	preview := BackfillPreview{ThroughSequence: through, Digest: digest, Totals: backfillTotals(items), Items: []BackfillItem{}}
	// The page holds at most limit items whose complete encoding fits
	// max_tool_result_bytes; one larger item is returned alone.
	for index := first; index < len(items) && len(preview.Items) < request.Limit; index++ {
		candidate := preview
		candidate.Items = append(append([]BackfillItem(nil), preview.Items...), items[index])
		if index+1 < len(items) {
			cursor := backfillCursor(items[index])
			candidate.NextCursor = &cursor
		} else {
			candidate.NextCursor = nil
		}
		encoded, err := json.Marshal(candidate)
		if err != nil {
			return BackfillPreview{}, err
		}
		if int64(len(encoded)) > r.settings.Get().MaxToolResultBytes && len(preview.Items) > 0 {
			break
		}
		preview = candidate
	}
	if len(preview.Items) > 0 && first+len(preview.Items) < len(items) {
		cursor := backfillCursor(preview.Items[len(preview.Items)-1])
		preview.NextCursor = &cursor
	}
	return preview, tx.Commit()
}

// backfillThrough is the requested cutoff, or the latest accepted sequence.
func (r *Repository) backfillThrough(ctx context.Context, database queryer, requested *int64) (int64, error) {
	var latest int64
	if err := database.QueryRowContext(ctx, "SELECT coalesce(max(accepted_sequence), 0) FROM messages").Scan(&latest); err != nil {
		return 0, fmt.Errorf("read latest accepted sequence: %w", err)
	}
	if requested == nil {
		return latest, nil
	}
	// A cutoff past the latest message is allowed: a purge can remove the
	// latest messages between pages, and the digest pins the set anyway.
	if *requested < 0 {
		return 0, fmt.Errorf("%w: through_sequence cannot be negative", ErrInvalidRequest)
	}
	return *requested, nil
}

// ApplyMentionBackfill writes the approved candidates in one transaction. An
// exact replay of the same key returns its recorded result before anything
// is recomputed; otherwise the set at through_sequence must still have the
// approved digest.
func (r *Repository) ApplyMentionBackfill(ctx context.Context, actor Actor, request BackfillRequest) (BackfillApplyResult, error) {
	if err := validateIdempotencyKey(request.IdempotencyKey); err != nil {
		return BackfillApplyResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	if request.ThroughSequence == nil || request.ExpectedDigest == "" {
		return BackfillApplyResult{}, fmt.Errorf("%w: apply needs through_sequence and expected_digest from the approved dry run", ErrInvalidRequest)
	}
	encoded, err := json.Marshal(map[string]any{"mapping": request.Mapping, "through_sequence": *request.ThroughSequence, "expected_digest": request.ExpectedDigest})
	if err != nil {
		return BackfillApplyResult{}, err
	}
	requestDigest := sha256.Sum256(encoded)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.flushPendingTerminals(ctx); err != nil {
		return BackfillApplyResult{}, err
	}
	var result BackfillApplyResult
	err = r.withWrite(ctx, func(tx *sql.Tx) error {
		if actor.Role != session.RoleOperator {
			return ErrForbidden
		}
		if err := r.authorizeRoomAdmin(ctx, tx, actor, true); err != nil {
			return err
		}
		scope := backfillScope
		var storedDigest []byte
		var recorded string
		err = tx.QueryRowContext(ctx, `SELECT request_digest_sha256, result_json FROM mention_backfill_requests
WHERE project_id = ? AND actor_scope = ? AND idempotency_key = ?`, r.store.ProjectID(), scope, request.IdempotencyKey).Scan(&storedDigest, &recorded)
		if err == nil {
			if string(storedDigest) != string(requestDigest[:]) {
				return ErrIdempotencyConflict
			}
			return json.Unmarshal([]byte(recorded), &result)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read backfill ledger: %w", err)
		}
		if err := validateBackfillMapping(ctx, tx, request.Mapping); err != nil {
			return err
		}
		through, err := r.backfillThrough(ctx, tx, request.ThroughSequence)
		if err != nil {
			return err
		}
		items, digest, err := computeBackfill(ctx, tx, request.Mapping, through)
		if err != nil {
			return err
		}
		if digest != request.ExpectedDigest {
			return ErrBackfillDigestMismatch
		}
		now := r.now().UnixMicro()
		result = BackfillApplyResult{ThroughSequence: through, Digest: digest}
		for begin := 0; begin < len(items); {
			end := begin
			for end < len(items) && items[end].MessageID == items[begin].MessageID {
				end++
			}
			var spans []MentionSpan
			var rules []string
			for _, item := range items[begin:end] {
				if item.Kind == "candidate" {
					spans = append(spans, MentionSpan{Start: item.Start, Length: item.Length, Kind: "member", TargetID: *item.TargetID})
					rules = append(rules, *item.RuleID)
				}
			}
			if len(spans) > 0 {
				if err := insertMentionsTx(ctx, tx, items[begin].MessageID, spans, "backfill", rules, now); err != nil {
					return err
				}
				if _, err := r.appendEventSequence(ctx, tx, actor, "message.mentions.updated", "message", items[begin].MessageID, nil, nil); err != nil {
					return err
				}
				result.AppliedSpans += len(spans)
				result.ChangedMessages++
			}
			begin = end
		}
		recordedResult, err := json.Marshal(result)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO mention_backfill_requests(
project_id, actor_scope, idempotency_key, request_digest_sha256, result_json, created_at_us) VALUES(?, ?, ?, ?, ?, ?)`,
			r.store.ProjectID(), scope, request.IdempotencyKey, requestDigest[:], string(recordedResult), now); err != nil {
			return fmt.Errorf("record backfill: %w", err)
		}
		return nil
	})
	return result, err
}

// ParseBackfillMapping decodes mapping rules strictly: unknown fields and
// JSON null are refused, and before is an RFC 3339 time.
func ParseBackfillMapping(raw json.RawMessage) ([]BackfillRule, error) {
	var items []json.RawMessage
	if err := strictDecode(raw, &items); err != nil {
		return nil, fmt.Errorf("invalid mapping: %w", err)
	}
	rules := make([]BackfillRule, 0, len(items))
	for index, item := range items {
		var wire struct {
			ID           *string `json:"id"`
			Token        *string `json:"token"`
			Before       *string `json:"before"`
			MemberID     *string `json:"member_id"`
			CurrentNames *bool   `json:"current_names"`
		}
		if err := strictDecode(item, &wire); err != nil {
			return nil, fmt.Errorf("invalid mapping rule %d: %w", index+1, err)
		}
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(item, &fields)
		for name, value := range fields {
			if string(value) == "null" {
				return nil, fmt.Errorf("invalid mapping rule %d: %s must not be null", index+1, name)
			}
		}
		var rule BackfillRule
		if wire.ID != nil {
			rule.ID = *wire.ID
		}
		if wire.Token != nil {
			rule.Token = *wire.Token
		}
		if wire.MemberID != nil {
			rule.MemberID = *wire.MemberID
		}
		if wire.CurrentNames != nil {
			rule.CurrentNames = *wire.CurrentNames
		}
		if wire.Before != nil {
			before, err := time.Parse(time.RFC3339Nano, *wire.Before)
			if err != nil {
				return nil, fmt.Errorf("invalid mapping rule %d: before must be an RFC 3339 time", index+1)
			}
			before = before.UTC()
			rule.Before = &before
		}
		rules = append(rules, rule)
	}
	return rules, nil
}
