package conversation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

type fakeStore struct {
	binding    store.Binding
	records    []turnlog.Turn // ascending seq
	states     map[string]string
	payloads   map[string]store.DirectPayload
	correlated []string
}

func (f *fakeStore) DirectPayloads(_ context.Context, ids []string) (map[string]store.DirectPayload, error) {
	out := map[string]store.DirectPayload{}
	for _, id := range ids {
		if value, ok := f.payloads[id]; ok {
			out[id] = value
		}
	}
	return out, nil
}

func (f *fakeStore) CorrelateDirect(_ context.Context, id string) error {
	f.correlated = append(f.correlated, id)
	delete(f.payloads, id)
	delete(f.states, id)
	return nil
}

func (f *fakeStore) Get(_ context.Context, id string) (store.Binding, error) {
	if id != f.binding.ID {
		return store.Binding{}, store.ErrNotFound
	}
	return f.binding, nil
}

func (f *fakeStore) newest(match func(turnlog.Turn) bool, limit int) []turnlog.Turn {
	var out []turnlog.Turn
	for i := len(f.records) - 1; i >= 0 && len(out) < limit; i-- {
		if match(f.records[i]) {
			out = append(out, f.records[i])
		}
	}
	return out
}

func (f *fakeStore) ListTurns(_ context.Context, _ string, before int64, limit int) ([]turnlog.Turn, error) {
	return f.newest(func(t turnlog.Turn) bool { return before == 0 || t.Seq < before }, limit), nil
}

func (f *fakeStore) TurnsByKeys(_ context.Context, _ string, keys []string) ([]turnlog.Turn, error) {
	set := map[string]bool{}
	for _, key := range keys {
		set[key] = true
	}
	return f.newest(func(t turnlog.Turn) bool {
		for _, key := range recordKeys(t) {
			if set[key] {
				return true
			}
		}
		return false
	}, 1000), nil
}

func (f *fakeStore) LogOnlyCandidates(_ context.Context, _ string, after, before int64, limit int) ([]turnlog.Turn, error) {
	return f.newest(func(t turnlog.Turn) bool {
		return t.Seq > after && (before == 0 || t.Seq < before) &&
			(t.NativeTurnID == "" || t.State == turnlog.StateRejected || t.State == turnlog.StateCancelledBeforeSubmit || t.State == turnlog.StatePending || f.payloads[t.TurnID].Text != "")
	}, limit), nil
}

func (f *fakeStore) AttemptStates(_ context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	for _, id := range ids {
		if state, ok := f.states[id]; ok {
			out[id] = state
		}
	}
	return out, nil
}

// fakeReader serves native turns newest first with an index cursor.
type fakeReader struct {
	turns       []history.Turn // newest first
	unavailable *history.Unavailable
	err         error
	item        history.Item
	itemErr     error
}

func (f *fakeReader) Page(_ context.Context, _ history.Target, cursor string, limit, _ int) (history.Page, error) {
	if f.err != nil {
		return history.Page{}, f.err
	}
	if f.unavailable != nil {
		return history.Page{Unavailable: f.unavailable}, nil
	}
	start := 0
	if cursor != "" {
		if _, err := fmt.Sscanf(cursor, "i%d", &start); err != nil {
			return history.Page{}, history.ErrBadCursor
		}
	}
	end := start + limit
	page := history.Page{}
	if end < len(f.turns) {
		page.NextCursor = fmt.Sprintf("i%d", end)
	} else {
		end = len(f.turns)
	}
	page.Turns = append(page.Turns, f.turns[start:end]...)
	return page, nil
}

func (f *fakeReader) Item(context.Context, history.Target, string, string, int64) (history.Item, error) {
	return f.item, f.itemErr
}

func (f *fakeReader) Find(context.Context, history.Target, string, time.Time) (history.Finding, error) {
	return history.Finding{}, nil
}

var base = time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)

func at(minutes int) *time.Time { t := base.Add(time.Duration(minutes) * time.Minute); return &t }

func record(seq int64, trigger turnlog.Trigger, state turnlog.State, mod func(*turnlog.Turn)) turnlog.Turn {
	t := turnlog.Turn{Seq: seq, TurnID: fmt.Sprintf("trn_%026d", seq), BindingID: "bnd_x", Trigger: trigger, State: state,
		NativeSessionID: "sess", TextSHA256: "00", CreatedAt: *at(int(seq)), SubmittedAt: at(int(seq))}
	if trigger == turnlog.TriggerWake {
		t.NativeInputID = fmt.Sprintf("inp_%026d", seq)
		t.NativeKey = t.NativeInputID
	}
	if mod != nil {
		mod(&t)
	}
	return t
}

func native(key string, minute int, keys ...string) history.Turn {
	return history.Turn{Key: key, NativeTurnID: key, Inputs: []history.Input{{Keys: keys, At: at(minute)}}, StartedAt: at(minute),
		Items: []history.Item{{ID: key + "-p", Kind: history.KindPrompt}}}
}

func newService(records []turnlog.Turn, turns []history.Turn) (Service, *fakeStore, *fakeReader) {
	st := &fakeStore{binding: store.Binding{ID: "bnd_x", AdapterID: "codex-app-server", NativeLocator: "sess"}, records: records, states: map[string]string{}}
	rd := &fakeReader{turns: turns}
	return Service{Store: st, Readers: map[string]history.Reader{"codex-app-server": rd}}, st, rd
}

func walk(t *testing.T, s Service, limit int) ([]Entry, int) {
	t.Helper()
	var all []Entry
	cursor, pages := "", 0
	for {
		page, err := s.Conversation(context.Background(), "bnd_x", limit, cursor)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		all = append(all, page.Entries...)
		if page.NextCursor == nil {
			return all, pages
		}
		cursor = *page.NextCursor
		if pages > 50 {
			t.Fatal("cursor never ends")
		}
	}
}

// The merged view joins a native turn to its records by key, adds a self entry
// for a native turn nobody submitted, and shows a record the harness never took
// on its own; nothing is dropped or shown twice across pages.
func TestConversationJoinsNativeTurnsToRecordsAndKeepsLogOnlyOnes(t *testing.T) {
	records := []turnlog.Turn{
		record(1, turnlog.TriggerOnboarding, turnlog.StateEnded, func(t *turnlog.Turn) {
			t.NativeInputID, t.NativeKey, t.OnboardingCorrelation, t.Disposition = "", "onb", "onb", turnlog.Completed
		}),
		record(2, turnlog.TriggerWake, turnlog.StateEnded, func(t *turnlog.Turn) { t.Disposition = turnlog.Completed }),
		record(3, turnlog.TriggerWake, turnlog.StateRejected, func(t *turnlog.Turn) { t.RejectReason = "native_busy" }),
		record(4, turnlog.TriggerWake, turnlog.StateEnded, func(t *turnlog.Turn) { t.Disposition = turnlog.Failed }),
		record(5, turnlog.TriggerWake, turnlog.StateSubmitted, func(t *turnlog.Turn) { t.Error = turnlog.DeliveryUncertain }),
	}
	turns := []history.Turn{
		native("n4", 4, records[3].NativeKey),
		native("n3", 3), // started by the harness itself
		native("n2", 2, records[1].NativeKey),
		native("n1", 1, "onb"),
	}
	service, _, _ := newService(records, turns)
	entries, pages := walk(t, service, 2)
	if pages < 2 {
		t.Fatalf("pages = %d", pages)
	}
	var got []string
	for _, e := range entries {
		switch e.Source {
		case "log_only":
			got = append(got, "log:"+e.Turns[0].TurnID[len(e.Turns[0].TurnID)-1:])
		case "native_only":
			got = append(got, "self:"+e.Native.Key)
		default:
			got = append(got, "joined:"+e.Native.Key)
		}
	}
	want := []string{"log:5", "joined:n4", "self:n3", "log:3", "joined:n2", "joined:n1"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("entries = %v\nwant     %v", got, want)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		for _, turn := range e.Turns {
			if seen[turn.TurnID] {
				t.Fatalf("record %s shown twice", turn.TurnID)
			}
			seen[turn.TurnID] = true
		}
	}
	if len(seen) != len(records) {
		t.Fatalf("shown %d of %d records", len(seen), len(records))
	}
}

func TestDirectDisplayProjectionMovesFromStripToNativeExactlyOnce(t *testing.T) {
	direct := record(1, turnlog.TriggerDirect, turnlog.StateSubmitted, func(turn *turnlog.Turn) {
		turn.DirectMessageID = "chat_00000000000000000000000001"
		turn.NativeInputID = "inp_00000000000000000000000001"
		turn.NativeKey = turn.NativeInputID
		turn.AuthorMemberID = "mem_author"
	})
	header := "[Teamup direct message " + direct.DirectMessageID + " from Alice]\n" +
		"This is a direct message, not a room message. Your reply here is shown to Alice.\n\n"
	nativeTurn := native("native-1", 1, direct.NativeInputID)
	nativeTurn.Items[0].Text = &history.Excerpt{Text: header + "hello", Bytes: int64(len(header) + 5)}
	service, st, _ := newService([]turnlog.Turn{direct}, []history.Turn{nativeTurn})
	st.states[direct.TurnID] = turnlog.AttemptAdmitted
	st.payloads = map[string]store.DirectPayload{direct.TurnID: {Text: "hello", SubmittedText: header + "hello", AttemptState: turnlog.AttemptAdmitted}}

	page, err := service.Conversation(context.Background(), "bnd_x", 10, "")
	if err != nil || len(page.Entries) != 1 || page.Entries[0].Source != "joined" || len(page.Entries[0].Turns) != 1 {
		t.Fatalf("page = %+v, %v", page, err)
	}
	item := page.Entries[0].Native.Items[0]
	if item.DisplayText == nil || item.DisplayText.Text != "hello" || item.DisplayText.Truncated || item.HeaderUnmatched || strings.Contains(item.DisplayText.Text, "Teamup direct message") {
		t.Fatalf("display item = %+v", item)
	}
	if len(st.correlated) != 1 || st.correlated[0] != direct.TurnID || len(st.payloads) != 0 {
		t.Fatalf("correlation = %v payloads=%v", st.correlated, st.payloads)
	}
}

func TestDirectDisplayProjectionPreservesPreTruncatedNativeSize(t *testing.T) {
	direct := record(1, turnlog.TriggerDirect, turnlog.StateSubmitted, func(turn *turnlog.Turn) {
		turn.DirectMessageID = "chat_00000000000000000000000001"
		turn.NativeInputID = "inp_00000000000000000000000001"
		turn.NativeKey = turn.NativeInputID
	})
	header := "[Teamup direct message " + direct.DirectMessageID + " from Alice]\n" +
		"This is a direct message, not a room message. Your reply here is shown to Alice.\n\n"
	body := strings.Repeat("x", 600)
	full := header + body
	const nativeLimit = 200
	nativeTurn := native("native-1", 1, direct.NativeInputID)
	nativeTurn.Items[0].Text = &history.Excerpt{Text: full[:nativeLimit], Bytes: int64(len(full)), Truncated: true}
	service, st, _ := newService([]turnlog.Turn{direct}, []history.Turn{nativeTurn})
	st.states[direct.TurnID] = turnlog.AttemptAdmitted
	st.payloads = map[string]store.DirectPayload{direct.TurnID: {Text: body, AttemptState: turnlog.AttemptAdmitted}}

	page, err := service.Conversation(context.Background(), "bnd_x", 10, "")
	if err != nil {
		t.Fatal(err)
	}
	display := page.Entries[0].Native.Items[0].DisplayText
	if display == nil || display.Bytes != int64(len(body)) || !display.Truncated || display.Text != body[:nativeLimit-len(header)] || strings.Contains(display.Text, "Teamup direct message") {
		t.Fatalf("display = %+v", display)
	}
}

func TestAdmittedDirectAbsentFromNativePageStaysInStripExactlyOnce(t *testing.T) {
	direct := record(1, turnlog.TriggerDirect, turnlog.StateSubmitted, func(turn *turnlog.Turn) {
		turn.DirectMessageID = "chat_00000000000000000000000001"
		turn.NativeInputID = "inp_00000000000000000000000001"
		turn.NativeKey = turn.NativeInputID
		turn.NativeTurnID = "native-not-on-this-page"
		turn.AuthorMemberID = "mem_author"
	})
	service, st, _ := newService([]turnlog.Turn{direct}, []history.Turn{native("unrelated", 2, "other-input")})
	st.states[direct.TurnID] = turnlog.AttemptAdmitted
	st.payloads = map[string]store.DirectPayload{direct.TurnID: {Text: "still held", AttemptState: turnlog.AttemptAdmitted}}

	page, err := service.Conversation(context.Background(), "bnd_x", 10, "")
	if err != nil {
		t.Fatal(err)
	}
	var occurrences int
	for _, entry := range page.Entries {
		for _, turn := range entry.Turns {
			if turn.TurnID == direct.TurnID {
				occurrences++
				if entry.Source != "log_only" || turn.DisplayText == nil || turn.DisplayText.Text != "still held" || turn.Delivery != turnlog.AttemptAdmitted {
					t.Fatalf("strip entry = %+v", entry)
				}
			}
		}
	}
	if occurrences != 1 || len(st.correlated) != 0 || len(st.payloads) != 1 {
		t.Fatalf("occurrences=%d correlated=%v payloads=%v", occurrences, st.correlated, st.payloads)
	}
}

func TestDirectDisplayProjectionIsBoundedAndFailsClosedOnHeaderMismatch(t *testing.T) {
	direct := record(1, turnlog.TriggerDirect, turnlog.StateSubmitted, func(turn *turnlog.Turn) {
		turn.DirectMessageID = "chat_00000000000000000000000001"
		turn.NativeInputID, turn.NativeKey, turn.AuthorMemberID = "inp_00000000000000000000000001", "inp_00000000000000000000000001", "mem_author"
	})
	nativeTurn := native("native-1", 1, direct.NativeInputID)
	raw := "[Teamup direct message " + direct.DirectMessageID + " from Mallory]\nwrong fixed line\n\n秘密abcdef"
	nativeTurn.Items[0].Text = &history.Excerpt{Text: raw, Bytes: int64(len(raw))}
	service, st, _ := newService([]turnlog.Turn{direct}, []history.Turn{nativeTurn})
	service.PreviewBytes = 7
	st.states[direct.TurnID] = turnlog.AttemptAdmitted
	st.payloads = map[string]store.DirectPayload{direct.TurnID: {Text: "秘密abcdef", AttemptState: turnlog.AttemptAdmitted}}
	page, err := service.Conversation(context.Background(), "bnd_x", 10, "")
	if err != nil {
		t.Fatal(err)
	}
	display := page.Entries[0].Native.Items[0]
	if !display.HeaderUnmatched || display.DisplayText == nil || !display.DisplayText.Truncated || display.DisplayText.Bytes != int64(len(raw)) || len(display.DisplayText.Text) > 7 {
		t.Fatalf("unmatched display = %+v", display)
	}

	pending := direct
	pending.State, pending.NativeKey, pending.NativeTurnID = turnlog.StatePending, "", ""
	strip, stripStore, reader := newService([]turnlog.Turn{pending}, nil)
	reader.unavailable = &history.Unavailable{Code: history.WorkerNotRunning, Summary: "stopped"}
	strip.PreviewBytes = 7
	stripStore.states[pending.TurnID] = turnlog.AttemptQueued
	stripStore.payloads = map[string]store.DirectPayload{pending.TurnID: {Text: "秘密abcdef", AttemptState: turnlog.AttemptQueued}}
	stripPage, err := strip.Conversation(context.Background(), "bnd_x", 10, "")
	if err != nil {
		t.Fatal(err)
	}
	turn := stripPage.Entries[0].Turns[0]
	if turn.DisplayText == nil || !turn.DisplayText.Truncated || turn.DisplayText.Bytes != int64(len("秘密abcdef")) || len(turn.DisplayText.Text) > 7 {
		t.Fatalf("strip display = %+v", turn.DisplayText)
	}
}

func TestDirectHeaderWithControlInAuthorFailsClosed(t *testing.T) {
	chatID := "chat_00000000000000000000000001"
	raw := "[Teamup direct message " + chatID + " from Ali\tce]\n" +
		"This is a direct message, not a room message. Your reply here is shown to Ali\tce.\n\nsecret"
	if got, ok := stripDirectHeader(raw, chatID); ok || got != raw {
		t.Fatalf("stripDirectHeader returned (%q, %v)", got, ok)
	}
}

// Whatever the page size, the walk shows the same entries in the same order.
func TestConversationWalkDoesNotDependOnThePageSize(t *testing.T) {
	var records []turnlog.Turn
	var turns []history.Turn
	for i := int64(1); i <= 9; i++ {
		records = append(records, record(i, turnlog.TriggerWake, turnlog.StateEnded, func(t *turnlog.Turn) { t.Disposition = turnlog.Completed }))
	}
	records = append(records, record(10, turnlog.TriggerWake, turnlog.StateRejected, func(t *turnlog.Turn) { t.RejectReason = "native_busy" }))
	for i := 9; i >= 1; i-- {
		turns = append(turns, native(fmt.Sprintf("n%d", i), i, records[i-1].NativeKey))
	}
	reference, _ := walk(t, mustService(records, turns), 50)
	for _, limit := range []int{1, 2, 3, 4, 7} {
		got, _ := walk(t, mustService(records, turns), limit)
		if len(got) != len(reference) {
			t.Fatalf("limit %d: %d entries, want %d", limit, len(got), len(reference))
		}
		for i := range got {
			if got[i].Source != reference[i].Source || got[i].Trigger != reference[i].Trigger ||
				(got[i].Native == nil) != (reference[i].Native == nil) || (got[i].Native != nil && got[i].Native.Key != reference[i].Native.Key) ||
				(len(got[i].Turns) > 0 && got[i].Turns[0].TurnID != reference[i].Turns[0].TurnID) {
				t.Fatalf("limit %d entry %d differs: %+v vs %+v", limit, i, got[i], reference[i])
			}
		}
	}
}

func mustService(records []turnlog.Turn, turns []history.Turn) Service {
	s, _, _ := newService(records, turns)
	return s
}

// Several submissions that joined one native turn (a steer) are one entry that
// says its reply answers them together; controls stay events on their records.
func TestSteeredSubmissionsShareOneEntryAndControlsAreNotEntries(t *testing.T) {
	first := record(1, turnlog.TriggerWake, turnlog.StateEnded, func(t *turnlog.Turn) {
		t.Disposition, t.NativeTurnID = turnlog.Completed, "n1"
		t.ControlEvents = []turnlog.ControlEvent{{Kind: turnlog.ControlStopTask, At: *at(1), Result: "requested"}}
	})
	second := record(2, turnlog.TriggerWake, turnlog.StateEnded, func(t *turnlog.Turn) {
		t.Disposition, t.NativeTurnID, t.SteeredInto = turnlog.Completed, "n1", "n1"
	})
	service, _, _ := newService([]turnlog.Turn{first, second}, []history.Turn{native("n1", 1, first.NativeKey, second.NativeKey)})
	page, err := service.Conversation(context.Background(), "bnd_x", 0, "")
	if err != nil || len(page.Entries) != 1 || len(page.Entries[0].Turns) != 2 {
		t.Fatalf("page = %+v %v", page, err)
	}
	entry := page.Entries[0]
	if !contains(entry.Notes, "reply_answers_inputs_together") || len(entry.Turns[0].ControlEvents) != 1 || entry.Turns[0].ControlEvents[0].Kind != "stop_task" || entry.Turns[1].SteeredInto != "n1" {
		t.Fatalf("entry = %+v", entry)
	}
	if len(page.Entries) != 1 {
		t.Fatal("a control became an entry")
	}
}

// A history that cannot be read is reported, never returned as an empty
// conversation, and the log is still shown.
func TestUnavailableHistoryIsReportedAndTheLogStillShown(t *testing.T) {
	records := []turnlog.Turn{
		record(1, turnlog.TriggerWake, turnlog.StateEnded, func(t *turnlog.Turn) { t.Disposition = turnlog.Completed }),
		record(2, turnlog.TriggerWake, turnlog.StateRejected, func(t *turnlog.Turn) { t.RejectReason = "native_busy" }),
		record(3, turnlog.TriggerWake, turnlog.StateEnded, func(t *turnlog.Turn) { t.Disposition = turnlog.Failed }),
	}
	for name, setup := range map[string]func(*fakeReader){
		"worker not running": func(r *fakeReader) {
			r.unavailable = &history.Unavailable{Code: history.WorkerNotRunning, Summary: "stopped"}
		},
		"read error": func(r *fakeReader) { r.err = errors.New("boom") },
	} {
		t.Run(name, func(t *testing.T) {
			service, _, reader := newService(records, []history.Turn{native("n", 1)})
			setup(reader)
			var all []Entry
			cursor := ""
			for pages := 0; pages < 10; pages++ {
				page, err := service.Conversation(context.Background(), "bnd_x", 2, cursor)
				if err != nil {
					t.Fatal(err)
				}
				if page.History.Available || page.History.Unavailable == nil || page.History.Unavailable.Code == "" {
					t.Fatalf("history = %+v", page.History)
				}
				all = append(all, page.Entries...)
				if page.NextCursor == nil {
					break
				}
				cursor = *page.NextCursor
			}
			if len(all) != 3 || all[0].Turns[0].TurnID != records[2].TurnID || all[2].Turns[0].TurnID != records[0].TurnID {
				t.Fatalf("entries = %+v", all)
			}
			for _, e := range all {
				if e.Source != "log_only" || e.Native != nil {
					t.Fatalf("entry = %+v", e)
				}
			}
		})
	}
}

func TestNoReaderAndNoNativeConversationAreUnavailableNotEmpty(t *testing.T) {
	service, st, _ := newService([]turnlog.Turn{record(1, turnlog.TriggerWake, turnlog.StateRejected, func(t *turnlog.Turn) { t.RejectReason = "x" })}, nil)
	service.Readers = nil
	page, err := service.Conversation(context.Background(), "bnd_x", 0, "")
	if err != nil || page.History.Available || len(page.Entries) != 1 {
		t.Fatalf("no reader: %+v %v", page, err)
	}
	service.Readers = map[string]history.Reader{"codex-app-server": &fakeReader{}}
	st.binding.NativeLocator = ""
	page, err = service.Conversation(context.Background(), "bnd_x", 0, "")
	if err != nil || page.History.Available || page.History.Unavailable == nil {
		t.Fatalf("no native session: %+v %v", page, err)
	}
}

func TestCursorsMustBeOurs(t *testing.T) {
	service, _, _ := newService(nil, nil)
	for _, bad := range []string{"%%%", "e30", "eyJrIjoieCJ9"} {
		if _, err := service.Conversation(context.Background(), "bnd_x", 0, bad); !errors.Is(err, ErrInvalidCursor) {
			t.Errorf("conversation cursor %q = %v", bad, err)
		}
		if _, err := service.Turns(context.Background(), "bnd_x", 0, bad); !errors.Is(err, ErrInvalidCursor) {
			t.Errorf("turns cursor %q = %v", bad, err)
		}
	}
	if _, err := service.Conversation(context.Background(), "bnd_missing", 0, ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown binding = %v", err)
	}
}

func TestTurnsPageNewestFirstWithDeliveryStateAndNoText(t *testing.T) {
	var records []turnlog.Turn
	for i := int64(1); i <= 5; i++ {
		records = append(records, record(i, turnlog.TriggerWake, turnlog.StateEnded, func(t *turnlog.Turn) { t.Disposition = turnlog.Completed }))
	}
	direct := record(6, turnlog.TriggerDirect, turnlog.StateSubmitted, func(t *turnlog.Turn) {
		t.DirectMessageID, t.AuthorMemberID, t.Error = "chat_x", "mem_a", turnlog.DeliveryUncertain
	})
	records = append(records, direct)
	service, st, _ := newService(records, nil)
	st.states[direct.TurnID] = turnlog.AttemptUncertain
	first, err := service.Turns(context.Background(), "bnd_x", 4, "")
	if err != nil || len(first.Turns) != 4 || first.NextCursor == nil || first.Turns[0].TurnID != direct.TurnID || first.Turns[0].Delivery != "uncertain" {
		t.Fatalf("first = %+v %v", first, err)
	}
	second, err := service.Turns(context.Background(), "bnd_x", 4, *first.NextCursor)
	if err != nil || len(second.Turns) != 2 || second.NextCursor != nil || second.Turns[1].TurnID != records[0].TurnID {
		t.Fatalf("second = %+v %v", second, err)
	}
}

func TestItemReadsWholeAndPropagatesTheReaderAnswers(t *testing.T) {
	service, _, reader := newService(nil, nil)
	reader.item = history.Item{ID: "i1", Kind: history.KindAssistant}
	if item, err := service.Item(context.Background(), "bnd_x", "t", "i1"); err != nil || item.ID != "i1" {
		t.Fatalf("%+v %v", item, err)
	}
	reader.itemErr = history.ItemTooLarge{Bytes: 9, Budget: 3}
	var tooLarge history.ItemTooLarge
	if _, err := service.Item(context.Background(), "bnd_x", "t", "i1"); !errors.As(err, &tooLarge) || tooLarge.Bytes != 9 {
		t.Fatalf("%v", err)
	}
	service.Readers = nil
	if _, err := service.Item(context.Background(), "bnd_x", "t", "i1"); !errors.Is(err, ErrNoReader) {
		t.Fatalf("%v", err)
	}
}

// Two records that hold the same native turn ID join that turn and say its
// reply answers them together, even when the history lists only the first
// input (a summary page leaves the steered one out).
func TestRecordsSharingANativeTurnIDJoinEvenWhenOnlyTheFirstInputIsListed(t *testing.T) {
	first := record(1, turnlog.TriggerWake, turnlog.StateEnded, func(t *turnlog.Turn) { t.Disposition, t.NativeTurnID = turnlog.Completed, "n1" })
	steer := record(2, turnlog.TriggerWake, turnlog.StateEnded, func(t *turnlog.Turn) { t.Disposition, t.NativeTurnID = turnlog.Completed, "n1" })
	service, _, _ := newService([]turnlog.Turn{first, steer}, []history.Turn{native("n1", 1, first.NativeKey)})
	page, err := service.Conversation(context.Background(), "bnd_x", 0, "")
	if err != nil || len(page.Entries) != 1 || len(page.Entries[0].Turns) != 2 {
		t.Fatalf("page = %+v %v", page, err)
	}
	entry := page.Entries[0]
	if entry.Source != "joined" || !contains(entry.Notes, "reply_answers_inputs_together") ||
		entry.Turns[0].TurnID != first.TurnID || entry.Turns[1].TurnID != steer.TurnID {
		t.Fatalf("entry = %+v", entry)
	}
}
