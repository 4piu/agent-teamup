package codexhistory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history"
)

const thread = "01a14c2a-6d3c-7891-b79b-07440c1462f5"

var target = history.Target{BindingID: "bnd_1", AdapterID: codex.AdapterID, NativeSessionID: thread}

func fixture[T any](t *testing.T, name string) T {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var value T
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(name, err)
	}
	return value
}

func liveFixture(t *testing.T, name, method string) codex.LiveItem {
	t.Helper()
	notification := fixture[struct {
		Params struct {
			ThreadID string           `json:"threadId"`
			TurnID   string           `json:"turnId"`
			Item     codex.ThreadItem `json:"item"`
		} `json:"params"`
	}](t, name)
	return codex.LiveItem{Method: method, ThreadID: notification.Params.ThreadID, TurnID: notification.Params.TurnID, Item: notification.Params.Item}
}

type call struct {
	cursor string
	limit  int
	view   string
}

// fake is a Source with scripted pages keyed by the native cursor.
type fake struct {
	pages      map[string]codex.TurnPage
	items      map[string]codex.ItemPage // key turnID|cursor
	status     string
	statusErr  error
	listErr    error
	live       []codex.LiveItem
	turnCalls  []call
	itemCalls  int
	statusRead int
	// loaded counts LoadThread calls; loadErr fails them; afterLoad, when set,
	// replaces the pages once the thread is loaded.
	loaded    int
	loadErr   error
	afterLoad map[string]codex.TurnPage
	// itemFor answers a turn's item pages (by turn and cursor), counting bytes.
	itemFor func(turnID, cursor string) codex.ItemPage
}

func (f *fake) ListTurns(_ context.Context, id, cursor string, limit int, view string) (codex.TurnPage, error) {
	f.turnCalls = append(f.turnCalls, call{cursor, limit, view})
	if f.listErr != nil {
		return codex.TurnPage{}, f.listErr
	}
	return f.pages[cursor], nil
}
func (f *fake) ListItems(_ context.Context, id, turnID, cursor string, limit int) (codex.ItemPage, error) {
	f.itemCalls++
	if f.itemFor != nil {
		return f.itemFor(turnID, cursor), nil
	}
	return f.items[turnID+"|"+cursor], nil
}
func (f *fake) LoadThread(context.Context, string) error {
	f.loaded++
	if f.loadErr == nil && f.afterLoad != nil {
		f.pages, f.status = f.afterLoad, "idle"
	}
	return f.loadErr
}
func (f *fake) ThreadStatus(context.Context, string) (string, error) {
	f.statusRead++
	return f.status, f.statusErr
}
func (f *fake) LiveItems(string) []codex.LiveItem { return f.live }

func reader(f *fake) *Reader {
	return New(func(string) (Source, bool) { return f, f != nil })
}

func noReader() *Reader { return New(func(string) (Source, bool) { return nil, false }) }

func rpcError(code int, message string) error {
	return &codex.ControllerError{Kind: codex.ErrorRPC, Method: "thread/turns/list", Code: code, Message: message}
}

func TestPageWalkNewestFirstWithOpaqueCursorsAndCappedLimit(t *testing.T) {
	steered := fixture[codex.NativeTurn](t, "turn-steered.json")
	empty := fixture[codex.NativeTurn](t, "turn-empty-reply.json")
	failed := fixture[codex.NativeTurn](t, "turn-failed.json")
	f := &fake{pages: map[string]codex.TurnPage{
		"":   {Turns: []codex.NativeTurn{steered, empty}, NextCursor: "n1"},
		"n1": {Turns: []codex.NativeTurn{failed}},
	}}
	r := reader(f)
	first, err := r.Page(context.Background(), target, "", 500, 0)
	if err != nil || first.Unavailable != nil || len(first.Turns) != 2 || first.NextCursor == "" || first.NextCursor == "n1" {
		t.Fatalf("%+v %v", first, err)
	}
	if got := f.turnCalls[0]; got.limit != history.MaxPageTurns || got.view != "summary" || got.cursor != "" {
		t.Fatalf("%+v", got)
	}
	second, err := r.Page(context.Background(), target, first.NextCursor, 0, 0)
	if err != nil || len(second.Turns) != 1 || second.NextCursor != "" || second.Turns[0].Key != failed.ID {
		t.Fatalf("%+v %v", second, err)
	}
	if got := f.turnCalls[1]; got.cursor != "n1" || got.limit != history.DefaultPageTurns {
		t.Fatalf("%+v", got)
	}
	if first.Turns[0].Key != steered.ID || first.Turns[0].NativeTurnID != steered.ID {
		t.Fatalf("%+v", first.Turns[0])
	}
	for _, bad := range []string{"n1", "cx1.", "cx1.!!!"} {
		if _, err := r.Page(context.Background(), target, bad, 5, 0); !errors.Is(err, history.ErrBadCursor) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
}

func TestSteeredTurnListsEveryInputAndSaysRepliesAnswerTogether(t *testing.T) {
	f := &fake{pages: map[string]codex.TurnPage{"": {Turns: []codex.NativeTurn{fixture[codex.NativeTurn](t, "turn-steered.json")}}}}
	page, err := reader(f).Page(context.Background(), target, "", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	turn := page.Turns[0]
	var keys []string
	for _, input := range turn.Inputs {
		keys = append(keys, strings.Join(input.Keys, ","))
	}
	if strings.Join(keys, " ") != "inp_spike000000000000000000a0 inp_spike000000000000000000b8 inp_spike000000000000000000c4" {
		t.Fatalf("%v", keys)
	}
	if len(turn.Notes) != 1 || turn.Notes[0] != "reply_answers_inputs_together" {
		t.Fatalf("%v", turn.Notes)
	}
	if turn.Running || turn.NativeTerminal != "completed" || turn.StartedAt == nil || turn.EndedAt == nil || turn.EndedAt.Unix() != 1792279237 {
		t.Fatalf("%+v", turn)
	}
	var kinds []history.ItemKind
	for _, item := range turn.Items {
		kinds = append(kinds, item.Kind)
	}
	want := []history.ItemKind{history.KindPrompt, history.KindPrompt, history.KindPrompt, history.KindTool, history.KindAssistant}
	if len(kinds) != len(want) {
		t.Fatalf("%v", kinds)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("%v", kinds)
		}
	}
	command := turn.Items[3].Tool
	if command.Name != "command" || command.Status != "completed" || command.ExitCode == nil || *command.ExitCode != 0 || !strings.Contains(command.Arguments.Text, "sleep 20") {
		t.Fatalf("%+v", command)
	}
	if turn.Items[4].Text.Text != "ok done" {
		t.Fatalf("%+v", turn.Items[4])
	}
}

func TestSingleInputTurnHasNoTogetherNote(t *testing.T) {
	turn := fixture[codex.NativeTurn](t, "turn-empty-reply.json")
	f := &fake{pages: map[string]codex.TurnPage{"": {Turns: []codex.NativeTurn{turn}}}}
	page, _ := reader(f).Page(context.Background(), target, "", 10, 0)
	if len(page.Turns[0].Notes) != 0 || len(page.Turns[0].Inputs) != 1 {
		t.Fatalf("%+v", page.Turns[0])
	}
}

func TestEmptyReplyIsNativeNotDerived(t *testing.T) {
	f := &fake{pages: map[string]codex.TurnPage{"": {Turns: []codex.NativeTurn{fixture[codex.NativeTurn](t, "turn-empty-reply.json")}}}}
	page, _ := reader(f).Page(context.Background(), target, "", 10, 0)
	items := page.Turns[0].Items
	last := items[len(items)-1]
	if last.Kind != history.KindEmptyReply || last.Derived || last.Text != nil {
		t.Fatalf("%+v", last)
	}
	for _, item := range items {
		if item.Kind == history.KindTool {
			t.Fatalf("reasoning rendered as %+v", item)
		}
	}
}

func TestFailedTurnShowsErrorKindAndNativeTerminal(t *testing.T) {
	f := &fake{pages: map[string]codex.TurnPage{"": {Turns: []codex.NativeTurn{fixture[codex.NativeTurn](t, "turn-failed.json")}}}}
	page, _ := reader(f).Page(context.Background(), target, "", 10, 0)
	turn := page.Turns[0]
	if turn.NativeTerminal != "failed/usageLimitExceeded" || turn.Running || turn.EndedAt == nil {
		t.Fatalf("%+v", turn)
	}
	if len(turn.Items) != 1 || turn.Items[0].Kind != history.KindError || !strings.Contains(turn.Items[0].Text.Text, "usageLimitExceeded") || !strings.Contains(turn.Items[0].Text.Text, "usage limit") {
		t.Fatalf("%+v", turn.Items)
	}
}

func TestInterruptedTurnWithoutItemsShowsDerivedCancelled(t *testing.T) {
	f := &fake{pages: map[string]codex.TurnPage{"": {Turns: []codex.NativeTurn{fixture[codex.NativeTurn](t, "turn-interrupted.json")}}}}
	page, _ := reader(f).Page(context.Background(), target, "", 10, 0)
	turn := page.Turns[0]
	if turn.NativeTerminal != "interrupted" || len(turn.Items) != 1 || turn.Items[0].Kind != history.KindCancelled || !turn.Items[0].Derived {
		t.Fatalf("%+v", turn)
	}
}

func TestColdStoreIsNotLoadedNeverAnEmptyConversation(t *testing.T) {
	// The live controller reports the thread not loaded and loading it fails:
	// not loaded, never an empty conversation.
	f := &fake{status: "notLoaded", pages: map[string]codex.TurnPage{}, loadErr: errors.New("another client holds the thread")}
	page, err := reader(f).Page(context.Background(), target, "", 10, 0)
	if err != nil || page.Unavailable == nil || page.Unavailable.Code != history.NotLoaded || len(page.Turns) != 0 || f.loaded != 1 {
		t.Fatalf("%+v %v loads=%d", page, err, f.loaded)
	}
	// A loaded thread with no turns is a real empty conversation.
	loaded := &fake{status: "idle", pages: map[string]codex.TurnPage{}}
	page, err = reader(loaded).Page(context.Background(), target, "", 10, 0)
	if err != nil || page.Unavailable != nil || len(page.Turns) != 0 {
		t.Fatalf("%+v %v", page, err)
	}
	// An empty later page is the end, not a cold store.
	f.statusRead = 0
	later := reader(f)
	if page, _ = later.Page(context.Background(), target, encodeCursor("n9"), 10, 0); page.Unavailable != nil || f.statusRead != 0 {
		t.Fatalf("%+v reads=%d", page, f.statusRead)
	}
	// A failing metadata read is a failed read, not an empty page.
	broken := &fake{statusErr: errors.New("boom"), pages: map[string]codex.TurnPage{}}
	if page, _ = reader(broken).Page(context.Background(), target, "", 10, 0); page.Unavailable == nil || page.Unavailable.Code != history.ReadFailed {
		t.Fatalf("%+v", page)
	}
}

func TestWorkerNotRunningIsUnavailableForEveryCall(t *testing.T) {
	r := noReader()
	page, err := r.Page(context.Background(), target, "", 10, 0)
	if err != nil || page.Unavailable == nil || page.Unavailable.Code != history.WorkerNotRunning {
		t.Fatalf("%+v %v", page, err)
	}
	finding, err := r.Find(context.Background(), target, "inp_x", time.Time{})
	if err != nil || finding.Unavailable == nil || finding.Unavailable.Code != history.WorkerNotRunning || finding.Found || finding.Gone {
		t.Fatalf("%+v %v", finding, err)
	}
	if _, err = r.Item(context.Background(), target, "t", "i", 100); !errors.Is(err, ErrWorkerNotRunning) {
		t.Fatal(err)
	}
}

func TestUnsupportedVersionIsUnavailableNotAWholeHistoryRead(t *testing.T) {
	f := &fake{listErr: &codex.Unsupported{Method: "thread/turns/list", Cause: rpcError(-32601, "Method not found")}}
	r := reader(f)
	page, err := r.Page(context.Background(), target, "", 10, 0)
	if err != nil || page.Unavailable == nil || page.Unavailable.Code != history.UnsupportedVersion {
		t.Fatalf("%+v %v", page, err)
	}
	finding, err := r.Find(context.Background(), target, "inp_x", time.Time{})
	if err != nil || finding.Unavailable == nil || finding.Unavailable.Code != history.UnsupportedVersion || finding.Found || finding.Gone {
		t.Fatalf("%+v %v", finding, err)
	}
	if f.statusRead != 0 {
		t.Fatal("status read after an unsupported call")
	}
}

func TestReadFailureIsUnavailableAndCancellationIsAnError(t *testing.T) {
	f := &fake{listErr: errors.New("transport ended")}
	page, err := reader(f).Page(context.Background(), target, "", 10, 0)
	if err != nil || page.Unavailable == nil || page.Unavailable.Code != history.ReadFailed {
		t.Fatalf("%+v %v", page, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = reader(f).Page(ctx, target, "", 10, 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestLiveRunningCommandOverlaysTheRunningTurnOnly(t *testing.T) {
	running := fixture[codex.NativeTurn](t, "turn-running.json")
	started := liveFixture(t, "live-command-started.json", "item/started")
	f := &fake{pages: map[string]codex.TurnPage{"": {Turns: []codex.NativeTurn{running}}}, live: []codex.LiveItem{started}}
	page, err := reader(f).Page(context.Background(), target, "", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	turn := page.Turns[0]
	if !turn.Running || turn.NativeTerminal != "" || turn.EndedAt != nil || len(turn.Items) != 2 {
		t.Fatalf("%+v", turn)
	}
	live := turn.Items[1]
	if !live.Live || live.Kind != history.KindTool || live.Tool.Status != "running" || live.ID != "exec-6b4ec725-92d0-4160-b710-1c4cd4e814e7" || !strings.Contains(live.Tool.Arguments.Text, "sleep 20") {
		t.Fatalf("%+v", live)
	}
	if turn.Items[0].Live {
		t.Fatal("stored item marked live")
	}

	// Once the completion is observed the live item is gone (the stored
	// history shows it).
	completed := started
	completed.Method = "item/completed"
	f.live = []codex.LiveItem{started, completed}
	page, _ = reader(f).Page(context.Background(), target, "", 10, 0)
	if len(page.Turns[0].Items) != 1 {
		t.Fatalf("%+v", page.Turns[0].Items)
	}

	// A turn that is not running never gets an overlay, and an item already
	// stored is not shown twice.
	ended := running
	ended.Status = "completed"
	f.live = []codex.LiveItem{started}
	f.pages[""] = codex.TurnPage{Turns: []codex.NativeTurn{ended}}
	page, _ = reader(f).Page(context.Background(), target, "", 10, 0)
	if len(page.Turns[0].Items) != 1 {
		t.Fatalf("%+v", page.Turns[0].Items)
	}
	stored := running
	stored.Items = append(append([]codex.ThreadItem(nil), running.Items...), started.Item)
	f.pages[""] = codex.TurnPage{Turns: []codex.NativeTurn{stored}}
	page, _ = reader(f).Page(context.Background(), target, "", 10, 0)
	for _, item := range page.Turns[0].Items {
		if item.Live {
			t.Fatalf("duplicate live item %+v", item)
		}
	}
}

func TestPreviewCutsItemText(t *testing.T) {
	turn := fixture[codex.NativeTurn](t, "turn-steered.json")
	f := &fake{pages: map[string]codex.TurnPage{"": {Turns: []codex.NativeTurn{turn}}}}
	page, _ := reader(f).Page(context.Background(), target, "", 10, 10)
	prompt := page.Turns[0].Items[0].Text
	if !prompt.Truncated || len(prompt.Text) > 10 || prompt.Bytes < 40 {
		t.Fatalf("%+v", prompt)
	}
}

func itemRow(t *testing.T, id, textValue string) codex.TurnItem {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"type": "agentMessage", "id": id, "text": textValue, "phase": "final_answer"})
	var item codex.ThreadItem
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	started := int64(1792279237051)
	return codex.TurnItem{TurnID: "turn-a", Item: item, StartedAtMs: &started}
}

func TestItemReturnsWholeItemAcrossPagesAndRefusesTooLarge(t *testing.T) {
	big := strings.Repeat("x", 5000)
	f := &fake{items: map[string]codex.ItemPage{
		"turn-a|":   {Items: []codex.TurnItem{itemRow(t, "i3", "three")}, NextCursor: "c1"},
		"turn-a|c1": {Items: []codex.TurnItem{itemRow(t, "i2", big), itemRow(t, "i1", "one")}},
	}}
	r := reader(f)
	whole, err := r.Item(context.Background(), target, "turn-a", "i2", 1<<20)
	if err != nil || whole.Text.Truncated || whole.Text.Text != big || whole.ID != "i2" {
		t.Fatalf("%+v %v", whole, err)
	}
	_, err = r.Item(context.Background(), target, "turn-a", "i2", 1000)
	var tooLarge history.ItemTooLarge
	if !errors.As(err, &tooLarge) || tooLarge.Budget != 1000 || tooLarge.Bytes < 5000 {
		t.Fatalf("%v", err)
	}
	if _, err = r.Item(context.Background(), target, "turn-a", "missing", 1000); !errors.Is(err, history.ErrItemNotFound) {
		t.Fatal(err)
	}
	if _, err = r.Item(context.Background(), target, "turn-a", "i1", 0); err == nil {
		t.Fatal("a missing budget was accepted")
	}
}

func TestItemFindsARunningCommandInTheLiveBuffer(t *testing.T) {
	started := liveFixture(t, "live-command-started.json", "item/started")
	f := &fake{items: map[string]codex.ItemPage{}, live: []codex.LiveItem{started}}
	item, err := reader(f).Item(context.Background(), target, started.TurnID, started.Item.ID, 1<<20)
	if err != nil || !item.Live || item.Tool.Status != "running" {
		t.Fatalf("%+v %v", item, err)
	}
}

func TestFindFoundNotFoundSinceAndGone(t *testing.T) {
	steered := fixture[codex.NativeTurn](t, "turn-steered.json")
	empty := fixture[codex.NativeTurn](t, "turn-empty-reply.json")
	failed := fixture[codex.NativeTurn](t, "turn-failed.json")
	f := &fake{pages: map[string]codex.TurnPage{
		"":   {Turns: []codex.NativeTurn{steered}, NextCursor: "n1"},
		"n1": {Turns: []codex.NativeTurn{empty}, NextCursor: "n2"},
		"n2": {Turns: []codex.NativeTurn{failed}},
	}}
	r := reader(f)

	// A steered input is found, in the turn that absorbed it.
	found, err := r.Find(context.Background(), target, "inp_spike000000000000000000c4", time.Time{})
	if err != nil || !found.Found || found.NativeTurnID != steered.ID || !found.Ended || found.NativeTerminal != "completed" || found.EndedAt == nil || len(f.turnCalls) != 1 || f.turnCalls[0].view != "full" {
		t.Fatalf("%+v %v calls=%v", found, err, f.turnCalls)
	}

	// A key two pages down is found, with the failure kind.
	f.turnCalls = nil
	f.pages["n2"] = codex.TurnPage{Turns: []codex.NativeTurn{withInput(failed, "inp_deep")}}
	found, err = r.Find(context.Background(), target, "inp_deep", time.Time{})
	if err != nil || !found.Found || found.NativeTerminal != "failed/usageLimitExceeded" || len(f.turnCalls) != 3 {
		t.Fatalf("%+v %v calls=%d", found, err, len(f.turnCalls))
	}

	// Not found only after the whole history was scanned.
	f.turnCalls = nil
	missing, err := r.Find(context.Background(), target, "inp_none", time.Time{})
	if err != nil || missing.Found || missing.Gone || missing.Unavailable != nil || len(f.turnCalls) != 3 {
		t.Fatalf("%+v %v calls=%d", missing, err, len(f.turnCalls))
	}

	// since stops the scan at the first turn that started before it; the turn
	// itself is still searched. The steered turn started in 2026-10 (unix
	// 1792279212); the empty-reply turn started earlier.
	f.turnCalls = nil
	since := time.Unix(1792279212, 0).Add(-time.Hour)
	bounded, err := r.Find(context.Background(), target, "inp_none", since)
	if err != nil || bounded.Found || bounded.Unavailable != nil || len(f.turnCalls) != 2 {
		t.Fatalf("%+v %v calls=%d", bounded, err, len(f.turnCalls))
	}
	// A key inside the last turn scanned is still found.
	inside, err := r.Find(context.Background(), target, firstKey(t, empty), since)
	if err != nil || !inside.Found {
		t.Fatalf("%+v %v", inside, err)
	}

	// Gone only when the server says the thread does not exist.
	gone := &fake{listErr: rpcError(-32600, "no rollout found for thread id "+thread)}
	finding, err := reader(gone).Find(context.Background(), target, "inp_x", time.Time{})
	if err != nil || !finding.Gone || finding.Found {
		t.Fatalf("%+v %v", finding, err)
	}
	other := &fake{listErr: rpcError(-32000, "database busy")}
	finding, err = reader(other).Find(context.Background(), target, "inp_x", time.Time{})
	if err != nil || finding.Gone || finding.Found || finding.Unavailable == nil || finding.Unavailable.Code != history.ReadFailed {
		t.Fatalf("%+v %v", finding, err)
	}
}

func TestFindOnAColdStoreThatCannotBeLoadedCannotTell(t *testing.T) {
	f := &fake{status: "notLoaded", pages: map[string]codex.TurnPage{}, loadErr: errors.New("busy")}
	finding, err := reader(f).Find(context.Background(), target, "inp_x", time.Time{})
	if err != nil || finding.Found || finding.Gone || finding.Unavailable == nil || finding.Unavailable.Code != history.NotLoaded {
		t.Fatalf("%+v %v", finding, err)
	}
}

func TestFindReportsAnUnfinishedTurnAsNotEnded(t *testing.T) {
	running := fixture[codex.NativeTurn](t, "turn-running.json")
	f := &fake{pages: map[string]codex.TurnPage{"": {Turns: []codex.NativeTurn{running}}}}
	found, err := reader(f).Find(context.Background(), target, "inp_spike000000000000000000a0", time.Time{})
	if err != nil || !found.Found || found.Ended || found.EndedAt != nil || found.NativeTerminal != "" {
		t.Fatalf("%+v %v", found, err)
	}
}

func firstKey(t *testing.T, turn codex.NativeTurn) string {
	t.Helper()
	for _, item := range turn.Items {
		if item.Type == "userMessage" {
			return item.ClientID
		}
	}
	t.Fatal("no user message")
	return ""
}

func withInput(turn codex.NativeTurn, clientID string) codex.NativeTurn {
	var item codex.ThreadItem
	_ = json.Unmarshal([]byte(`{"type":"userMessage","id":"u-deep","clientId":"`+clientID+`","content":[]}`), &item)
	turn.Items = append([]codex.ThreadItem{item}, turn.Items...)
	return turn
}

// A live controller that reports the recorded thread not loaded loads it, then
// reads it. A loaded thread, a genuinely empty one and a stopped worker load
// nothing.
func TestNotLoadedThreadIsLoadedBeforeTheFirstPage(t *testing.T) {
	steered := fixture[codex.NativeTurn](t, "turn-steered.json")
	f := &fake{status: "notLoaded", pages: map[string]codex.TurnPage{}, afterLoad: map[string]codex.TurnPage{"": {Turns: []codex.NativeTurn{steered}}}}
	page, err := reader(f).Page(context.Background(), target, "", 10, 0)
	if err != nil || page.Unavailable != nil || len(page.Turns) != 1 || f.loaded != 1 {
		t.Fatalf("%+v %v loads=%d", page, err, f.loaded)
	}
	if len(f.turnCalls) != 2 || f.turnCalls[0].cursor != "" || f.turnCalls[1].cursor != "" {
		t.Fatalf("the first page was not read again after the load: %+v", f.turnCalls)
	}
	// An empty thread that is loaded is not loaded again.
	empty := &fake{status: "idle", pages: map[string]codex.TurnPage{}}
	if page, err = reader(empty).Page(context.Background(), target, "", 10, 0); err != nil || page.Unavailable != nil || empty.loaded != 0 {
		t.Fatalf("%+v %v loads=%d", page, err, empty.loaded)
	}
	// A thread with turns is read without a status read or a load.
	busy := &fake{status: "notLoaded", pages: map[string]codex.TurnPage{"": {Turns: []codex.NativeTurn{steered}}}}
	if _, err = reader(busy).Page(context.Background(), target, "", 10, 0); err != nil || busy.loaded != 0 || busy.statusRead != 0 {
		t.Fatalf("loads=%d status reads=%d %v", busy.loaded, busy.statusRead, err)
	}
	// A later page is never a reason to load.
	later := &fake{status: "notLoaded", pages: map[string]codex.TurnPage{}}
	if _, err = reader(later).Page(context.Background(), target, encodeCursor("n9"), 10, 0); err != nil || later.loaded != 0 {
		t.Fatalf("loads=%d %v", later.loaded, err)
	}
	// A stopped worker has no controller to ask: nothing is loaded or started.
	stopped := New(func(string) (Source, bool) { return nil, false })
	if page, err = stopped.Page(context.Background(), target, "", 10, 0); err != nil || page.Unavailable == nil || page.Unavailable.Code != history.WorkerNotRunning {
		t.Fatalf("%+v %v", page, err)
	}
	// Find loads the same way.
	found := &fake{status: "notLoaded", pages: map[string]codex.TurnPage{}, afterLoad: map[string]codex.TurnPage{"": {Turns: []codex.NativeTurn{steered}}}}
	finding, err := reader(found).Find(context.Background(), target, "inp_spike000000000000000000a0", time.Time{})
	if err != nil || !finding.Found || found.loaded != 1 {
		t.Fatalf("%+v %v loads=%d", finding, err, found.loaded)
	}
	failing := &fake{status: "notLoaded", pages: map[string]codex.TurnPage{}, loadErr: errors.New("busy")}
	if finding, err = reader(failing).Find(context.Background(), target, "inp_x", time.Time{}); err != nil || finding.Found || finding.Unavailable == nil || finding.Unavailable.Code != history.NotLoaded {
		t.Fatalf("%+v %v", finding, err)
	}
}

func inputRow(t *testing.T, id, clientID string) codex.TurnItem {
	t.Helper()
	var item codex.ThreadItem
	raw := `{"type":"userMessage","id":"` + id + `","clientId":"` + clientID + `","content":[{"type":"text","text":"steer"}]}`
	if err := json.Unmarshal([]byte(raw), &item); err != nil {
		t.Fatal(err)
	}
	item.Raw = json.RawMessage(raw)
	return codex.TurnItem{Item: item}
}

// A summary is only a display summary: the reader opens each listed turn and
// takes every user message from its items, so a steered input a summary left
// out is still correlated.
func TestEveryStoredInputOfASummarizedTurnIsCorrelated(t *testing.T) {
	summary := fixture[codex.NativeTurn](t, "turn-empty-reply.json") // one user message in its summary
	f := &fake{pages: map[string]codex.TurnPage{"": {Turns: []codex.NativeTurn{summary}}}}
	f.itemFor = func(turnID, cursor string) codex.ItemPage {
		return codex.ItemPage{Items: []codex.TurnItem{inputRow(t, "u-late", "inp_steer0000000000000000a4"), inputRow(t, "u-first", "inp_first00000000000000000a0")}}
	}
	page, err := reader(f).Page(context.Background(), target, "", 10, 0)
	if err != nil || len(page.Turns) != 1 {
		t.Fatalf("%+v %v", page, err)
	}
	turn := page.Turns[0]
	var keys []string
	for _, input := range turn.Inputs {
		keys = append(keys, strings.Join(input.Keys, ","))
	}
	// Oldest first, as the turn happened.
	if strings.Join(keys, " ") != "inp_first00000000000000000a0 inp_steer0000000000000000a4" || !strings.Contains(strings.Join(turn.Notes, ","), "reply_answers_inputs_together") ||
		strings.Contains(strings.Join(turn.Notes, ","), "inputs_incomplete") {
		t.Fatalf("keys=%v notes=%v", keys, turn.Notes)
	}
	if f.itemCalls != 1 {
		t.Fatalf("item reads = %d", f.itemCalls)
	}
}

// The reads are bounded: at most correlationItemPages item pages for a turn and
// correlationByteBudget bytes for a page of turns. Past a bound the turn is
// returned with what was read and the note inputs_incomplete.
func TestInputCorrelationReadsAreBounded(t *testing.T) {
	turns := make([]codex.NativeTurn, 6)
	for i := range turns {
		turns[i] = fixture[codex.NativeTurn](t, "turn-empty-reply.json")
		turns[i].ID = "turn-" + string(rune('a'+i))
	}
	t.Run("page bound per turn", func(t *testing.T) {
		f := &fake{pages: map[string]codex.TurnPage{"": {Turns: turns[:1]}}}
		f.itemFor = func(turnID, cursor string) codex.ItemPage {
			return codex.ItemPage{Items: []codex.TurnItem{inputRow(t, "u"+cursor, "inp_k"+cursor)}, NextCursor: cursor + "x"}
		}
		page, err := reader(f).Page(context.Background(), target, "", 10, 0)
		if err != nil || f.itemCalls != correlationItemPages || !strings.Contains(strings.Join(page.Turns[0].Notes, ","), "inputs_incomplete") {
			t.Fatalf("calls=%d notes=%v %v", f.itemCalls, page.Turns[0].Notes, err)
		}
	})
	t.Run("byte budget per page", func(t *testing.T) {
		chunk := strings.Repeat("x", 1<<20)
		f := &fake{pages: map[string]codex.TurnPage{"": {Turns: turns}}}
		f.itemFor = func(turnID, cursor string) codex.ItemPage {
			row := inputRow(t, "u-"+turnID+cursor, "inp_k"+turnID)
			row.Item.Raw = json.RawMessage(chunk)
			return codex.ItemPage{Items: []codex.TurnItem{row}, NextCursor: cursor + "x"}
		}
		page, err := reader(f).Page(context.Background(), target, "", 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		want := correlationByteBudget / (1 << 20)
		if f.itemCalls != want {
			t.Fatalf("item reads = %d, want %d (bytes %d)", f.itemCalls, want, correlationByteBudget)
		}
		for i, turn := range page.Turns {
			if !strings.Contains(strings.Join(turn.Notes, ","), "inputs_incomplete") {
				t.Fatalf("turn %d is shown as whole", i)
			}
		}
	})
	t.Run("a failing item read still returns the turn", func(t *testing.T) {
		f := &fake{pages: map[string]codex.TurnPage{"": {Turns: turns[:1]}}}
		f.itemFor = func(string, string) codex.ItemPage { return codex.ItemPage{} }
		if page, err := reader(f).Page(context.Background(), target, "", 10, 0); err != nil || len(page.Turns) != 1 {
			t.Fatalf("%+v %v", page, err)
		}
	})
}
