// Package conversation answers the read operations over a worker's
// conversation: the Teamup turn log, and the merge of that log with the
// harness's own native history. The merge is deterministic, adds no turns of
// its own (a control is an event on a turn, never a turn) and never shows a
// history it could not read as an empty one.
package conversation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
	"github.com/4piu/agent-teamup/protocol/limits"
)

// Store is the part of the manager's store the read operations use.
type Store interface {
	Get(context.Context, string) (store.Binding, error)
	ListTurns(ctx context.Context, bindingID string, beforeSeq int64, limit int) ([]turnlog.Turn, error)
	TurnsByKeys(ctx context.Context, bindingID string, keys []string) ([]turnlog.Turn, error)
	LogOnlyCandidates(ctx context.Context, bindingID string, after, before int64, limit int) ([]turnlog.Turn, error)
	AttemptStates(ctx context.Context, turnIDs []string) (map[string]string, error)
	DirectPayloads(ctx context.Context, turnIDs []string) (map[string]store.DirectPayload, error)
	CorrelateDirect(ctx context.Context, turnID string) error
}

// Service reads a worker's conversation.
type Service struct {
	Store   Store
	Readers map[string]history.Reader
	// PreviewBytes cuts an item's text in a page; zero means the default.
	PreviewBytes int
	// ItemBudget bounds one whole item; zero means the default.
	ItemBudget int64
	// Old Codex native history needs thread/resume to load. Clear forbids
	// resuming it, so the archived scope shows its saved turn log instead.
	clearedCodex bool
}

// DefaultItemBudget is the largest single item a reply carries.
const DefaultItemBudget = 192 << 10

var (
	// ErrInvalidCursor reports a cursor this service did not issue.
	ErrInvalidCursor = errors.New("invalid cursor")
	// ErrNoReader reports a worker whose harness has no history reader.
	ErrNoReader = errors.New("no history reader for this harness")
)

// LogTurn is a turn record as the operations show it: metadata only, never the
// prompt or reply text.
type LogTurn struct {
	TurnID                string `json:"turn_id"`
	Trigger               string `json:"trigger"`
	DirectMessageID       string `json:"direct_message_id,omitempty"`
	NativeInputID         string `json:"native_input_id,omitempty"`
	OnboardingCorrelation string `json:"onboarding_correlation,omitempty"`
	AuthorMemberID        string `json:"author_member_id,omitempty"`
	NativeSessionID       string `json:"native_session_id"`
	NativeKey             string `json:"native_key,omitempty"`
	NativeTurnID          string `json:"native_turn_id,omitempty"`
	SteeredInto           string `json:"steered_into,omitempty"`
	TextSHA256            string `json:"text_sha256"`
	TextBytes             int64  `json:"text_bytes"`
	State                 string `json:"state"`
	Disposition           string `json:"disposition,omitempty"`
	NativeTerminal        string `json:"native_terminal,omitempty"`
	Error                 string `json:"error,omitempty"`
	RejectReason          string `json:"reject_reason,omitempty"`
	// Delivery is the kept direct-message payload's state (queued, attempting,
	// admitted, uncertain); absent once the payload is gone.
	Delivery      string                 `json:"delivery,omitempty"`
	DisplayText   *history.Excerpt       `json:"display_text,omitempty"`
	ControlEvents []turnlog.ControlEvent `json:"control_events"`
	CreatedAt     time.Time              `json:"created_at"`
	SubmittedAt   *time.Time             `json:"submitted_at,omitempty"`
	StartedAt     *time.Time             `json:"started_at,omitempty"`
	EndedAt       *time.Time             `json:"ended_at,omitempty"`
}

// NewLogTurn shows a turn record the way the operations do. delivery is the
// state of the kept direct-message payload, empty when none is kept.
func NewLogTurn(t turnlog.Turn, delivery string) LogTurn { return logTurn(t, delivery) }

func logTurn(t turnlog.Turn, delivery string) LogTurn {
	events := t.ControlEvents
	if events == nil {
		events = []turnlog.ControlEvent{}
	}
	return LogTurn{
		TurnID: t.TurnID, Trigger: string(t.Trigger), DirectMessageID: t.DirectMessageID, NativeInputID: t.NativeInputID,
		OnboardingCorrelation: t.OnboardingCorrelation, AuthorMemberID: t.AuthorMemberID, NativeSessionID: t.NativeSessionID,
		NativeKey: t.NativeKey, NativeTurnID: t.NativeTurnID, SteeredInto: t.SteeredInto, TextSHA256: t.TextSHA256, TextBytes: t.TextBytes,
		State: string(t.State), Disposition: string(t.Disposition), NativeTerminal: t.NativeTerminal, Error: t.Error,
		RejectReason: t.RejectReason, Delivery: delivery, ControlEvents: events, CreatedAt: t.CreatedAt,
		SubmittedAt: t.SubmittedAt, StartedAt: t.StartedAt, EndedAt: t.EndedAt,
	}
}

func (s Service) projectedLogTurn(t turnlog.Turn, delivery string, payloads map[string]store.DirectPayload) LogTurn {
	result := logTurn(t, delivery)
	if payload, ok := payloads[t.TurnID]; ok {
		excerpt := history.NewExcerpt(payload.Text, s.preview())
		result.DisplayText = &excerpt
	}
	return result
}

// TurnsPage is one page of the turn log, newest first.
type TurnsPage struct {
	BindingID  string    `json:"binding_id"`
	Turns      []LogTurn `json:"turns"`
	NextCursor *string   `json:"next_cursor"`
}

// Turns returns a page of the worker's turn log.
func (s Service) Turns(ctx context.Context, bindingID string, limit int, cursor string) (TurnsPage, error) {
	if _, err := s.Store.Get(ctx, bindingID); err != nil {
		return TurnsPage{}, err
	}
	if limit == 0 {
		limit = history.DefaultPageTurns
	}
	var before int64
	if cursor != "" {
		var c turnsCursor
		if err := decodeCursor(cursor, &c); err != nil || c.Kind != "turns" || c.Before < 1 {
			return TurnsPage{}, ErrInvalidCursor
		}
		before = c.Before
	}
	turns, err := s.Store.ListTurns(ctx, bindingID, before, limit+1)
	if err != nil {
		return TurnsPage{}, err
	}
	page := TurnsPage{BindingID: bindingID, Turns: []LogTurn{}}
	more := len(turns) > limit
	if more {
		turns = turns[:limit]
	}
	delivery, err := s.deliveryStates(ctx, turns)
	if err != nil {
		return TurnsPage{}, err
	}
	for _, t := range turns {
		page.Turns = append(page.Turns, logTurn(t, delivery[t.TurnID]))
	}
	if more {
		next, err := encodeCursor(turnsCursor{Kind: "turns", Before: turns[len(turns)-1].Seq})
		if err != nil {
			return TurnsPage{}, err
		}
		page.NextCursor = &next
	}
	return page, nil
}

func (s Service) deliveryStates(ctx context.Context, turns []turnlog.Turn) (map[string]string, error) {
	var direct []string
	for _, t := range turns {
		if t.Trigger == turnlog.TriggerDirect {
			direct = append(direct, t.TurnID)
		}
	}
	return s.Store.AttemptStates(ctx, direct)
}

type turnsCursor struct {
	Kind   string `json:"k"`
	Before int64  `json:"b"`
}

// conversationCursor continues a merged page: where the native history
// resumes, the highest log sequence the next page may show, and, when the
// previous page left log-only records of its interval unshown, that
// interval's lower bound.
type conversationCursor struct {
	Kind string `json:"k"`
	// Mode is empty while walking native history, "rem" while showing the
	// log-only records an earlier page's interval left over, and "log" while the
	// native history is unavailable and only the log is walked.
	Mode   string `json:"m,omitempty"`
	Native string `json:"n,omitempty"`
	// Ceiling is the exclusive upper bound of the log sequence the page may
	// show; zero means no bound.
	Ceiling int64 `json:"c,omitempty"`
	// Floor is, in "rem" mode, the exclusive lower bound of the interval.
	Floor int64 `json:"f,omitempty"`
}

func encodeCursor(value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func decodeCursor(value string, target any) error {
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(data) > 4096 {
		return ErrInvalidCursor
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return ErrInvalidCursor
	}
	return nil
}

// Entry is one thing in the merged view: a native turn joined to the records
// of the submissions that produced it, a native turn nobody submitted through
// the manager, or a record that never reached a native turn.
type Entry struct {
	// Source is joined, native_only or log_only.
	Source string `json:"source"`
	// Trigger is wake, direct, onboarding or self.
	Trigger string `json:"trigger"`
	// Turns are the records that joined this entry (several when a Codex steer
	// put more than one submission into one native turn).
	Turns  []LogTurn     `json:"turns"`
	Native *history.Turn `json:"native"`
	// Disposition is the end of the entry as the turn log recorded it; absent
	// while it runs or when only the history is known.
	Disposition string    `json:"disposition,omitempty"`
	Notes       []string  `json:"notes,omitempty"`
	At          time.Time `json:"at"`
}

// ConversationPage is one page of the merged view, newest first.
type ConversationPage struct {
	BindingID string  `json:"binding_id"`
	Entries   []Entry `json:"entries"`
	// History says whether the native history could be shown for this page.
	History    HistoryState `json:"history"`
	NextCursor *string      `json:"next_cursor"`
}

// HistoryState is available, or the reason the native history is not.
type HistoryState struct {
	Available   bool                 `json:"available"`
	Unavailable *history.Unavailable `json:"unavailable,omitempty"`
}

// Conversation returns a page of the merged view whose complete JSON fits the core's result limit.
//
// Decision: fit the page by re-reading the native history with a smaller limit, not by cutting the page afterwards.
// Serves: every turn is shown exactly once, because the reader's own cursor always follows the last turn presented.
// Evidence: a Claude page of 20 turns was 0.9 to 2 MB against a 256 KiB limit, and the core's refusal left the command
// open for ever. Alternative: trim the page after the read, which skips the turns it drops. Cost: up to five reads
// (20, 10, 5, 2, 1) for an oversized page, about 55 ms each.
// A single turn that still does not fit has its previews shortened (16 KiB down to 1 KiB), and then keeps only its
// newest items that fit, with the count of earlier items left out in omitted_items.
func (s Service) conversationSingle(ctx context.Context, bindingID string, limit int, cursor string) (ConversationPage, error) {
	if limit == 0 {
		limit = history.DefaultPageTurns
	}
	for {
		page, err := s.conversationPage(ctx, bindingID, limit, cursor)
		if err != nil || fitsResultLimit(page) {
			return page, err
		}
		if limit > 1 {
			limit /= 2
			continue
		}
		break
	}
	// One turn (and its log-only neighbours) is still too big: shorten its previews, then drop its oldest items.
	var page ConversationPage
	for preview := s.preview(); ; preview /= 2 {
		if preview < minimumPreviewBytes {
			preview = minimumPreviewBytes
		}
		shorter := s
		shorter.PreviewBytes = preview
		var err error
		if page, err = shorter.conversationPage(ctx, bindingID, 1, cursor); err != nil || fitsResultLimit(page) {
			return page, err
		}
		if capped := capLogText(page, preview); fitsResultLimit(capped) {
			return capped, nil
		}
		if preview == minimumPreviewBytes {
			return fitByOmittingItems(page), nil
		}
	}
}

// minimumPreviewBytes is the smallest item preview tried before items are omitted.
const minimumPreviewBytes = 1 << 10

func encodedSize(page ConversationPage) int {
	data, err := json.Marshal(page)
	if err != nil {
		return 1 << 30
	}
	return len(data)
}

func fitsResultLimit(page ConversationPage) bool {
	return encodedSize(page) <= limits.MaxServiceCommandJSONBytes
}

// fitByOmittingItems keeps, in the page's turns, the newest items that fit and counts the earlier ones in omitted_items.
// It drops from the turn that holds the most item bytes first, and never empties a turn.
func fitByOmittingItems(page ConversationPage) ConversationPage {
	page.Entries = append([]Entry(nil), page.Entries...)
	for attempts := 0; attempts < 64 && !fitsResultLimit(page); attempts++ {
		excess := encodedSize(page) - limits.MaxServiceCommandJSONBytes + 64 // room for the omitted_items field itself
		largest, bytes := -1, 0
		for index := range page.Entries {
			native := page.Entries[index].Native
			if native == nil || len(native.Items) < 2 {
				continue
			}
			total := 0
			for _, item := range native.Items {
				if data, err := json.Marshal(item); err == nil {
					total += len(data)
				}
			}
			if total > bytes {
				largest, bytes = index, total
			}
		}
		if largest < 0 {
			break
		}
		native := page.Entries[largest].Native
		trimmed := *native
		dropped, freed := 0, 0
		for dropped < len(trimmed.Items)-1 && freed < excess {
			if data, err := json.Marshal(trimmed.Items[dropped]); err == nil {
				freed += len(data) + 1
			}
			dropped++
		}
		trimmed.Items = append([]history.Item(nil), trimmed.Items[dropped:]...)
		trimmed.OmittedItems += dropped
		page.Entries[largest].Native = &trimmed
	}
	// A remaining entry that still exceeds the limit has every text field cut, progressively, until the page fits.
	for limit := minimumPreviewBytes; !fitsResultLimit(page) && limit >= 16; limit /= 2 {
		page = capLogText(page, limit)
	}
	return page
}

// cutText cuts a string to at most limit bytes at a character boundary and marks the cut.
func cutText(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut] + "…"
}

// capLogText cuts every free-text field of the turn records to limit bytes. The page given is not modified.
func capLogText(page ConversationPage, limit int) ConversationPage {
	page.Entries = append([]Entry(nil), page.Entries...)
	for index := range page.Entries {
		turns := append([]LogTurn(nil), page.Entries[index].Turns...)
		for position := range turns {
			turn := &turns[position]
			turn.Error, turn.RejectReason = cutText(turn.Error, limit), cutText(turn.RejectReason, limit)
			turn.Disposition, turn.NativeTerminal = cutText(turn.Disposition, limit), cutText(turn.NativeTerminal, limit)
			events := append([]turnlog.ControlEvent(nil), turn.ControlEvents...)
			for i := range events {
				events[i].Result = cutText(events[i].Result, limit)
			}
			turn.ControlEvents = events
		}
		page.Entries[index].Turns = turns
	}
	return page
}

func (s Service) conversationPage(ctx context.Context, bindingID string, limit int, cursor string) (ConversationPage, error) {
	binding, err := s.Store.Get(ctx, bindingID)
	if err != nil {
		return ConversationPage{}, err
	}
	if limit == 0 {
		limit = history.DefaultPageTurns
	}
	var in conversationCursor
	if cursor != "" {
		if err := decodeCursor(cursor, &in); err != nil || in.Kind != "conv" || in.Ceiling < 0 || in.Floor < 0 ||
			(in.Mode != "" && in.Mode != "rem" && in.Mode != "log") {
			return ConversationPage{}, ErrInvalidCursor
		}
	}
	page := ConversationPage{BindingID: bindingID, Entries: []Entry{}, History: HistoryState{Available: true}}
	target := history.Target{BindingID: bindingID, AdapterID: binding.AdapterID, NativeSessionID: binding.NativeLocator}

	switch in.Mode {
	case "rem":
		// The previous page left log-only records of its interval unshown.
		return s.logOnlyPage(ctx, page, bindingID, in.Floor, in.Ceiling, limit, in.Native, false)
	case "log":
		page.History = s.unavailableState(ctx, target, binding.NativeLocator)
		return s.logOnlyPage(ctx, page, bindingID, 0, in.Ceiling, limit, "", true)
	}

	native := s.readNative(ctx, target, in.Native, limit)
	if native.Unavailable != nil {
		page.History = HistoryState{Unavailable: native.Unavailable}
		// Only the log can be shown: walk it by sequence.
		return s.logOnlyPage(ctx, page, bindingID, 0, in.Ceiling, limit, "", true)
	}

	records, err := s.recordsFor(ctx, bindingID, native.Turns)
	if err != nil {
		return ConversationPage{}, err
	}
	entries, matched, correlated := s.join(native.Turns, records, binding.NativeLocator)
	for _, turnID := range correlated {
		if err := s.Store.CorrelateDirect(ctx, turnID); err != nil {
			return ConversationPage{}, err
		}
	}
	delivery, err := s.deliveryStates(ctx, records)
	if err != nil {
		return ConversationPage{}, err
	}
	for i := range entries {
		for j := range entries[i].Turns {
			entries[i].Turns[j].Delivery = delivery[entries[i].Turns[j].TurnID]
		}
	}

	// The log-only interval of this page lies below the previous page's floor
	// and above this page's: the floor is the lowest log sequence of a record
	// matched to a turn here. The last page has no floor, so it shows what is
	// left. A page with nothing to anchor on shows no log-only records; a later
	// page, or the last, does.
	floor := lowestSequence(matched)
	if native.NextCursor != "" && floor == 0 {
		page.Entries = mergeOrder(entries, nil)
		next, err := encodeCursor(conversationCursor{Kind: "conv", Native: native.NextCursor, Ceiling: in.Ceiling})
		if err != nil {
			return ConversationPage{}, err
		}
		page.NextCursor = &next
		return page, nil
	}
	if native.NextCursor == "" {
		floor = 0
	}
	candidates, err := s.Store.LogOnlyCandidates(ctx, bindingID, floor, in.Ceiling, limit+len(matched)+1)
	if err != nil {
		return ConversationPage{}, err
	}
	var filtered []turnlog.Turn
	for _, c := range candidates {
		if _, joined := matched[c.TurnID]; !joined {
			filtered = append(filtered, c)
		}
	}
	remainder := len(filtered) > limit
	if remainder {
		filtered = filtered[:limit]
	}
	logDelivery, err := s.deliveryStates(ctx, filtered)
	if err != nil {
		return ConversationPage{}, err
	}
	logPayloads, err := s.directPayloads(ctx, filtered)
	if err != nil {
		return ConversationPage{}, err
	}
	var logOnly []Entry
	for _, c := range filtered {
		logOnly = append(logOnly, s.logOnlyEntry(c, logDelivery[c.TurnID], logPayloads))
	}
	page.Entries = mergeOrder(entries, logOnly)
	switch {
	case remainder:
		next, err := encodeCursor(conversationCursor{Kind: "conv", Mode: "rem", Native: native.NextCursor, Ceiling: filtered[len(filtered)-1].Seq, Floor: floor})
		if err != nil {
			return ConversationPage{}, err
		}
		page.NextCursor = &next
	case native.NextCursor != "":
		next, err := encodeCursor(conversationCursor{Kind: "conv", Native: native.NextCursor, Ceiling: floor})
		if err != nil {
			return ConversationPage{}, err
		}
		page.NextCursor = &next
	}
	return page, nil
}

// readNative reads a page of the harness's own history. What cannot be read is
// reported, never returned as an empty page.
func (s Service) readNative(ctx context.Context, target history.Target, cursor string, limit int) history.Page {
	if s.clearedCodex {
		return history.Page{Unavailable: &clearedCodexHistory}
	}
	reader := s.Readers[target.AdapterID]
	switch {
	case reader == nil:
		return history.Page{Unavailable: &history.Unavailable{Code: history.ReadFailed, Summary: ErrNoReader.Error()}}
	case target.NativeSessionID == "":
		return history.Page{Unavailable: &history.Unavailable{Code: history.ReadFailed, Summary: "the worker has no native conversation yet"}}
	}
	page, err := reader.Page(ctx, target, cursor, limit, s.preview())
	if err != nil {
		if errors.Is(err, history.ErrBadCursor) {
			return history.Page{Unavailable: &history.Unavailable{Code: history.ReadFailed, Summary: "the cursor is not valid for this history"}}
		}
		return history.Page{Unavailable: &history.Unavailable{Code: history.ReadFailed, Summary: "the native history could not be read"}}
	}
	return page
}

// unavailableState re-reads the newest page to say why the history is
// unavailable while only the log is being walked.
func (s Service) unavailableState(ctx context.Context, target history.Target, session string) HistoryState {
	if page := s.readNative(ctx, target, "", 1); page.Unavailable != nil {
		return HistoryState{Unavailable: page.Unavailable}
	}
	return HistoryState{Available: true}
}

// logOnlyPage shows records the harness has no turn for, newest first. above
// is the interval's exclusive lower bound and below its exclusive upper bound;
// whole means every record of the log is shown (the native history is
// unavailable), not only those without a native turn.
func (s Service) logOnlyPage(ctx context.Context, page ConversationPage, bindingID string, above, below int64, limit int, nativeNext string, whole bool) (ConversationPage, error) {
	var candidates []turnlog.Turn
	var err error
	if whole {
		candidates, err = s.Store.ListTurns(ctx, bindingID, below, limit+1)
	} else {
		candidates, err = s.Store.LogOnlyCandidates(ctx, bindingID, above, below, limit+1)
	}
	if err != nil {
		return ConversationPage{}, err
	}
	more := len(candidates) > limit
	if more {
		candidates = candidates[:limit]
	}
	delivery, err := s.deliveryStates(ctx, candidates)
	if err != nil {
		return ConversationPage{}, err
	}
	payloads, err := s.directPayloads(ctx, candidates)
	if err != nil {
		return ConversationPage{}, err
	}
	for _, c := range candidates {
		page.Entries = append(page.Entries, s.logOnlyEntry(c, delivery[c.TurnID], payloads))
	}
	var next conversationCursor
	switch {
	case more && whole:
		next = conversationCursor{Kind: "conv", Mode: "log", Ceiling: candidates[len(candidates)-1].Seq}
	case more:
		next = conversationCursor{Kind: "conv", Mode: "rem", Native: nativeNext, Ceiling: candidates[len(candidates)-1].Seq, Floor: above}
	case !whole && nativeNext != "":
		next = conversationCursor{Kind: "conv", Native: nativeNext, Ceiling: above}
	default:
		return page, nil
	}
	encoded, err := encodeCursor(next)
	if err != nil {
		return ConversationPage{}, err
	}
	page.NextCursor = &encoded
	return page, nil
}

func (s Service) preview() int {
	if s.PreviewBytes > 0 {
		return s.PreviewBytes
	}
	return history.DefaultPreviewBytes
}

// recordsFor finds the records of the submissions that produced the page's
// native turns, by every key the history carries.
func (s Service) recordsFor(ctx context.Context, bindingID string, turns []history.Turn) ([]turnlog.Turn, error) {
	var keys []string
	seen := map[string]bool{}
	add := func(key string) {
		if key != "" && !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	for _, turn := range turns {
		add(turn.NativeTurnID)
		for _, input := range turn.Inputs {
			for _, key := range input.Keys {
				add(key)
			}
		}
	}
	return s.Store.TurnsByKeys(ctx, bindingID, keys)
}

// lowestSequence is the lowest log sequence among the matched records, zero when
// none matched.
func lowestSequence(matched map[string]int64) int64 {
	var lowest int64
	for _, seq := range matched {
		if lowest == 0 || seq < lowest {
			lowest = seq
		}
	}
	return lowest
}

// join matches each native turn with the records whose keys it carries. A
// native turn with no record is one the manager did not submit. The second
// result is the set of records that joined a turn on this page.
func (s Service) join(turns []history.Turn, records []turnlog.Turn, nativeSessionID string) ([]Entry, map[string]int64, []string) {
	byKey := map[string][]int{}
	for i, r := range records {
		for _, key := range recordKeys(r) {
			byKey[key] = append(byKey[key], i)
		}
	}
	matched := map[string]int64{}
	var correlated []string
	var entries []Entry
	for _, turn := range turns {
		turn := turn
		used := map[int]bool{}
		var joined []turnlog.Turn
		collect := func(key string) {
			for _, i := range byKey[key] {
				if !used[i] {
					used[i] = true
					joined = append(joined, records[i])
				}
			}
		}
		collect(turn.NativeTurnID)
		for _, input := range turn.Inputs {
			for _, key := range input.Keys {
				collect(key)
			}
		}
		sort.Slice(joined, func(a, b int) bool { return joined[a].Seq < joined[b].Seq })
		entry := Entry{Native: &turn, Turns: []LogTurn{}, Notes: append([]string(nil), turn.Notes...)}
		for _, r := range joined {
			matched[r.TurnID] = r.Seq
			entry.Turns = append(entry.Turns, logTurn(r, ""))
			if correlatableDirect(r) && r.NativeSessionID == nativeSessionID {
				correlated = append(correlated, r.TurnID)
			}
		}
		projectDirectPrompts(&turn, joined, s.preview())
		switch {
		case len(joined) == 0:
			entry.Source, entry.Trigger = "native_only", "self"
		default:
			entry.Source, entry.Trigger = "joined", string(joined[0].Trigger)
			entry.Disposition = string(joined[len(joined)-1].Disposition)
			if len(joined) > 1 && !contains(entry.Notes, "reply_answers_inputs_together") {
				entry.Notes = append(entry.Notes, "reply_answers_inputs_together")
			}
		}
		entry.At = turnTime(turn, joined)
		entries = append(entries, entry)
	}
	return entries, matched, correlated
}

func (s Service) directPayloads(ctx context.Context, records []turnlog.Turn) (map[string]store.DirectPayload, error) {
	ids := make([]string, 0, len(records))
	for _, record := range records {
		if record.Trigger == turnlog.TriggerDirect {
			ids = append(ids, record.TurnID)
		}
	}
	return s.Store.DirectPayloads(ctx, ids)
}

func projectDirectPrompts(turn *history.Turn, records []turnlog.Turn, preview int) {
	promptIndexes := make([]int, 0, len(turn.Items))
	for i := range turn.Items {
		if turn.Items[i].Kind == history.KindPrompt {
			promptIndexes = append(promptIndexes, i)
		}
	}
	for inputIndex, input := range turn.Inputs {
		if inputIndex >= len(promptIndexes) {
			break
		}
		for _, record := range records {
			if !correlatableDirect(record) || !sharesKey(recordKeys(record), input.Keys) {
				continue
			}
			item := &turn.Items[promptIndexes[inputIndex]]
			if item.Text == nil {
				break
			}
			text, ok := stripDirectHeader(item.Text.Text, record.DirectMessageID)
			item.HeaderUnmatched = !ok
			if !ok {
				text = item.Text.Text
			}
			display := directDisplayExcerpt(*item.Text, text, ok, preview)
			item.DisplayText = &display
			break
		}
	}
}

func sharesKey(left, right []string) bool {
	set := make(map[string]bool, len(left))
	for _, value := range left {
		set[value] = true
	}
	for _, value := range right {
		if set[value] {
			return true
		}
	}
	return false
}

func correlatableDirect(record turnlog.Turn) bool {
	return record.Trigger == turnlog.TriggerDirect && (record.State == turnlog.StateSubmitted || record.State == turnlog.StateEnded)
}

func stripDirectHeader(text, chatID string) (string, bool) {
	firstPrefix := "[Teamup direct message " + chatID + " from "
	if !strings.HasPrefix(text, firstPrefix) {
		return text, false
	}
	rest := text[len(firstPrefix):]
	lineEnd := strings.IndexByte(rest, '\n')
	if lineEnd < 2 || rest[lineEnd-1] != ']' {
		return text, false
	}
	name := rest[:lineEnd-1]
	if strings.ContainsRune(name, ']') || strings.TrimSpace(name) != name || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return text, false
	}
	prefix := firstPrefix + name + "]\nThis is a direct message, not a room message. Your reply here is shown to " + name + ".\n\n"
	if !strings.HasPrefix(text, prefix) {
		return text, false
	}
	return text[len(prefix):], true
}

// directDisplayExcerpt preserves the native reader's knowledge of bytes it
// already cut. On an exact header match, only the transport header's known
// bytes are removed from the full size.
func directDisplayExcerpt(source history.Excerpt, text string, stripped bool, limit int) history.Excerpt {
	fullBytes := source.Bytes
	if stripped {
		fullBytes -= int64(len(source.Text) - len(text))
	}
	if fullBytes < 0 {
		fullBytes = 0
	}
	display := history.NewExcerpt(text, limit)
	display.Bytes = fullBytes
	display.Truncated = fullBytes > int64(len(display.Text))
	return display
}

func recordKeys(r turnlog.Turn) []string {
	var keys []string
	for _, key := range []string{r.NativeKey, r.NativeInputID, r.DirectMessageID, r.NativeTurnID, r.OnboardingCorrelation} {
		if key != "" {
			keys = append(keys, key)
		}
	}
	return keys
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func turnTime(turn history.Turn, joined []turnlog.Turn) time.Time {
	if len(joined) > 0 && joined[0].SubmittedAt != nil {
		return *joined[0].SubmittedAt
	}
	if turn.StartedAt != nil {
		return *turn.StartedAt
	}
	for _, input := range turn.Inputs {
		if input.At != nil {
			return *input.At
		}
	}
	return time.Time{}
}

func (s Service) logOnlyEntry(r turnlog.Turn, delivery string, payloads map[string]store.DirectPayload) Entry {
	entry := Entry{Source: "log_only", Trigger: string(r.Trigger), Turns: []LogTurn{s.projectedLogTurn(r, delivery, payloads)}, Disposition: string(r.Disposition), At: r.CreatedAt}
	if r.SubmittedAt != nil {
		entry.At = *r.SubmittedAt
	}
	return entry
}

// mergeOrder puts a page's entries newest first. Equal times keep the log's
// own order, so the same inputs always give the same page.
func mergeOrder(native, logOnly []Entry) []Entry {
	all := append(append([]Entry(nil), native...), logOnly...)
	sort.SliceStable(all, func(a, b int) bool { return all[a].At.After(all[b].At) })
	return all
}

// Item reads one item of one native turn whole.
func (s Service) Item(ctx context.Context, bindingID, turnKey, itemID string) (history.Item, error) {
	return s.itemFromSessions(ctx, bindingID, turnKey, itemID)
}

func (s Service) itemSingle(ctx context.Context, bindingID, turnKey, itemID string) (history.Item, error) {
	if s.clearedCodex {
		return history.Item{}, history.UnavailableError{Unavailable: clearedCodexHistory}
	}
	binding, err := s.Store.Get(ctx, bindingID)
	if err != nil {
		return history.Item{}, err
	}
	reader := s.Readers[binding.AdapterID]
	if reader == nil {
		return history.Item{}, ErrNoReader
	}
	budget := s.ItemBudget
	if budget <= 0 {
		budget = DefaultItemBudget
	}
	target := history.Target{BindingID: bindingID, AdapterID: binding.AdapterID, NativeSessionID: binding.NativeLocator}
	item, err := reader.Item(ctx, target, turnKey, itemID, budget)
	if err != nil || item.Kind != history.KindPrompt || item.Text == nil {
		return item, err
	}
	records, err := s.Store.TurnsByKeys(ctx, bindingID, []string{turnKey, itemID})
	if err != nil {
		return history.Item{}, err
	}
	for _, record := range records {
		if !correlatableDirect(record) || record.NativeSessionID != binding.NativeLocator {
			continue
		}
		text, matched := stripDirectHeader(item.Text.Text, record.DirectMessageID)
		item.HeaderUnmatched = !matched
		if !matched {
			text = item.Text.Text
		}
		display := directDisplayExcerpt(*item.Text, text, matched, int(budget))
		item.DisplayText = &display
		if err := s.Store.CorrelateDirect(ctx, record.TurnID); err != nil {
			return history.Item{}, err
		}
		break
	}
	return item, nil
}
