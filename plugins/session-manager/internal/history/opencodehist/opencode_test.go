package opencodehist

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
)

const session = "ses_eb3d81956ffejockKCkO9LElzH"

// fakeSource serves a recorded session, given oldest first, the way the
// server does: newest first, an opaque cursor, and no more than limit records.
type fakeSource struct {
	records []json.RawMessage
	active  bool
	gone    bool
	reads   int
}

func loadSource(t *testing.T, name string) *fakeSource {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var records []json.RawMessage
	if err := json.Unmarshal(data, &records); err != nil {
		t.Fatal(err)
	}
	return &fakeSource{records: records}
}

func (f *fakeSource) Messages(_ context.Context, id, cursor string, limit int) (opencode.MessagePage, error) {
	f.reads++
	if f.gone || id != session {
		return opencode.MessagePage{}, opencode.ErrSessionNotFound
	}
	offset := 0
	if cursor != "" {
		var err error
		if offset, err = strconv.Atoi(strings.TrimPrefix(cursor, "c")); err != nil {
			return opencode.MessagePage{}, errors.New("bad cursor")
		}
	}
	var page opencode.MessagePage
	for i := offset; i < len(f.records) && len(page.Records) < limit; i++ {
		page.Records = append(page.Records, f.records[len(f.records)-1-i])
		if i+1 < len(f.records) {
			page.Next = "c" + strconv.Itoa(i+1)
		} else {
			page.Next = ""
		}
	}
	return page, nil
}

func (f *fakeSource) SessionActive(context.Context, string) (bool, error) { return f.active, nil }

func readerOver(source Source) *Reader {
	return New(func(string) (Source, bool) { return source, source != nil })
}

var target = history.Target{BindingID: "bnd_1", AdapterID: "opencode", NativeSessionID: session}

func walkAll(t *testing.T, reader *Reader, pageTurns int) []history.Turn {
	t.Helper()
	var turns []history.Turn
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > 100 {
			t.Fatal("the walk does not end")
		}
		page, err := reader.Page(context.Background(), target, cursor, pageTurns, 0)
		if err != nil || page.Unavailable != nil {
			t.Fatalf("page: %v %+v", err, page.Unavailable)
		}
		if pageTurns <= history.MaxPageTurns && len(page.Turns) > pageTurns {
			t.Fatalf("page of %d turns for limit %d", len(page.Turns), pageTurns)
		}
		turns = append(turns, page.Turns...)
		if page.NextCursor == "" {
			return turns
		}
		cursor = page.NextCursor
	}
}

func keys(turns []history.Turn) []string {
	var out []string
	for _, turn := range turns {
		out = append(out, turn.Key)
	}
	return out
}

func TestWalkEqualsFullParseWhateverThePageSizes(t *testing.T) {
	want := []string{"msg_u8", "msg_u7", "msg_u6", "msg_u5", "msg_u3", "msg_u2", "msg_u1"}
	defer func(old int) { fetchRecords = old }(fetchRecords)
	for _, fetch := range []int{1, 2, 3, 5, 7, 50} {
		fetchRecords = fetch
		var reference []history.Turn
		for _, pageTurns := range []int{50, 1, 2, 3} {
			source := loadSource(t, "session.json")
			turns := walkAll(t, readerOver(source), pageTurns)
			if got := keys(turns); !reflect.DeepEqual(got, want) {
				t.Fatalf("fetch %d, %d turns per page: keys = %v", fetch, pageTurns, got)
			}
			if reference == nil {
				reference = turns
			} else if !reflect.DeepEqual(reference, turns) {
				t.Fatalf("fetch %d: pages of %d turns differ from the one-page parse", fetch, pageTurns)
			}
		}
	}
}

func TestTurnsDescribeInputsItemsAndTerminals(t *testing.T) {
	source := loadSource(t, "session.json")
	turns := walkAll(t, readerOver(source), 50)
	byKey := map[string]history.Turn{}
	for _, turn := range turns {
		byKey[turn.Key] = turn
	}

	plain := byKey["msg_u1"]
	if plain.NativeTerminal != "succeeded" || plain.Running || len(plain.Notes) != 0 || plain.EndedAt == nil || plain.StartedAt == nil {
		t.Fatalf("plain = %+v", plain)
	}
	if len(plain.Items) != 2 || plain.Items[0].Kind != history.KindPrompt || plain.Items[0].Text.Text != "hello plain" || plain.Items[1].Kind != history.KindAssistant || plain.Items[1].Text.Text != "fake reply 1" {
		t.Fatalf("plain items = %+v", plain.Items)
	}

	tool := byKey["msg_u2"]
	if len(tool.Items) != 3 || tool.Items[1].Kind != history.KindTool {
		t.Fatalf("tool items = %+v", tool.Items)
	}
	call := tool.Items[1].Tool
	if call.Name != "shell" || call.Status != "completed" || call.Result.Text != "done\n" || call.ExitCode == nil || *call.ExitCode != 0 || !strings.Contains(call.Arguments.Text, `"command":"sleep 25; echo done"`) {
		t.Fatalf("tool = %+v", call)
	}

	together := byKey["msg_u3"]
	if len(together.Inputs) != 2 || together.Inputs[0].Keys[0] != "msg_u3" || together.Inputs[1].Keys[0] != "msg_u4" || !reflect.DeepEqual(together.Notes, []string{NoteInputsTogether}) {
		t.Fatalf("together = %+v", together)
	}

	failed := byKey["msg_u5"]
	if failed.NativeTerminal != "failed" || len(failed.Items) != 2 || failed.Items[1].Kind != history.KindError || failed.Items[1].Text.Text != "fake harness error" {
		t.Fatalf("failed = %+v", failed)
	}

	aborted := byKey["msg_u6"]
	if aborted.NativeTerminal != "interrupted" {
		t.Fatalf("aborted = %+v", aborted)
	}
	var kinds []history.ItemKind
	for _, item := range aborted.Items {
		kinds = append(kinds, item.Kind)
	}
	if !reflect.DeepEqual(kinds, []history.ItemKind{history.KindPrompt, history.KindAssistant, history.KindCancelled, history.KindTool, history.KindCancelled}) {
		t.Fatalf("aborted kinds = %v", kinds)
	}
	if got := aborted.Items[3].Tool; got.Status != "failed" || got.Result.Text != "Tool execution interrupted" {
		t.Fatalf("aborted tool = %+v", got)
	}

	empty := byKey["msg_u7"]
	if len(empty.Items) != 2 || empty.Items[1].Kind != history.KindEmptyReply || empty.Items[1].Derived {
		t.Fatalf("empty = %+v", empty)
	}
}

func TestOrphanedTurnIsLabelledAndRunningTurnIsRunning(t *testing.T) {
	source := loadSource(t, "session.json")
	orphan := walkAll(t, readerOver(source), 50)[0]
	if orphan.Key != "msg_u8" || orphan.Running || orphan.NativeTerminal != "" || !reflect.DeepEqual(orphan.Notes, []string{NoteNoTerminal}) {
		t.Fatalf("orphan = %+v", orphan)
	}
	if len(orphan.Items) != 1 {
		t.Fatalf("an empty unfinished text must not show as a reply: %+v", orphan.Items)
	}

	source = loadSource(t, "running-and-large.json")
	source.active = true
	running := walkAll(t, readerOver(source), 50)[0]
	if !running.Running || len(running.Notes) != 0 || running.NativeTerminal != "" {
		t.Fatalf("running = %+v", running)
	}
	if got := running.Items[1].Tool; got == nil || got.Status != "running" || got.Result != nil {
		t.Fatalf("running tool = %+v", running.Items)
	}
}

func TestWorkerNotRunningReadsNothing(t *testing.T) {
	reader := New(func(string) (Source, bool) { return nil, false })
	page, err := reader.Page(context.Background(), target, "", 20, 0)
	if err != nil || page.Unavailable == nil || page.Unavailable.Code != history.WorkerNotRunning || len(page.Turns) != 0 {
		t.Fatalf("page = %+v, %v", page, err)
	}
	finding, err := reader.Find(context.Background(), target, "msg_u1", time.Time{})
	if err != nil || finding.Unavailable == nil || finding.Unavailable.Code != history.WorkerNotRunning || finding.Found {
		t.Fatalf("finding = %+v, %v", finding, err)
	}
	_, err = reader.Item(context.Background(), target, "msg_u1", "msg_u1", 100)
	var unavailable UnavailableError
	if !errors.As(err, &unavailable) || unavailable.Code != history.WorkerNotRunning {
		t.Fatalf("item = %v", err)
	}
}

func TestPreviewCutsAndItemReturnsWhole(t *testing.T) {
	source := loadSource(t, "running-and-large.json")
	reader := readerOver(source)
	page, err := reader.Page(context.Background(), target, "", 20, 100)
	if err != nil {
		t.Fatal(err)
	}
	reply := page.Turns[1].Items[1]
	if reply.Kind != history.KindAssistant || !reply.Text.Truncated || len(reply.Text.Text) != 100 || reply.Text.Bytes != 40000 {
		t.Fatalf("reply = %+v", reply.Text)
	}
	item, err := reader.Item(context.Background(), target, "msg_b1", reply.ID, 1<<20)
	if err != nil || item.Text.Truncated || item.Text.Bytes != 40000 || len(item.Text.Text) != 40000 {
		t.Fatalf("whole = %+v, %v", item.Text, err)
	}
	_, err = reader.Item(context.Background(), target, "msg_b1", reply.ID, 1000)
	var large history.ItemTooLarge
	if !errors.As(err, &large) || large.Bytes != 40000 || large.Budget != 1000 {
		t.Fatalf("too large = %v", err)
	}
	if _, err := reader.Item(context.Background(), target, "msg_b1", "msg_nothing", 1<<20); !errors.Is(err, history.ErrItemNotFound) {
		t.Fatalf("missing item = %v", err)
	}
	if _, err := reader.Item(context.Background(), target, "msg_nothing", reply.ID, 1<<20); !errors.Is(err, history.ErrItemNotFound) {
		t.Fatalf("missing turn = %v", err)
	}
}

func TestFind(t *testing.T) {
	defer func(old int) { fetchRecords = old }(fetchRecords)
	fetchRecords = 3
	source := loadSource(t, "session.json")
	reader := readerOver(source)
	ctx := context.Background()

	found, err := reader.Find(ctx, target, "msg_u4", time.Time{})
	if err != nil || !found.Found || !found.Ended || found.NativeTerminal != "succeeded" || found.EndedAt == nil {
		t.Fatalf("steered input = %+v, %v", found, err)
	}
	found, err = reader.Find(ctx, target, "msg_u6", time.Time{})
	if err != nil || !found.Found || found.NativeTerminal != "interrupted" {
		t.Fatalf("interrupted = %+v, %v", found, err)
	}
	found, err = reader.Find(ctx, target, "msg_u8", time.Time{})
	if err != nil || !found.Found || found.Ended || found.NativeTerminal != "" {
		t.Fatalf("orphan = %+v, %v", found, err)
	}
	missing, err := reader.Find(ctx, target, "msg_unknown", time.Time{})
	if err != nil || missing.Found || missing.Gone || missing.Unavailable != nil {
		t.Fatalf("not found = %+v, %v", missing, err)
	}

	// since stops the scan, and reports not found only for that range.
	var records []map[string]any
	for _, raw := range source.records {
		var rec map[string]any
		_ = json.Unmarshal(raw, &rec)
		records = append(records, rec)
	}
	created := func(id string) time.Time {
		for _, rec := range records {
			if rec["id"] == id {
				return time.UnixMilli(int64(rec["time"].(map[string]any)["created"].(float64)))
			}
		}
		t.Fatal(id)
		return time.Time{}
	}
	source.reads = 0
	cut, err := reader.Find(ctx, target, "msg_u1", created("msg_u7"))
	if err != nil || cut.Found {
		t.Fatalf("since = %+v, %v", cut, err)
	}
	cutReads := source.reads
	source.reads = 0
	if all, _ := reader.Find(ctx, target, "msg_u1", time.Time{}); !all.Found || source.reads <= cutReads {
		t.Fatalf("since must stop the scan early: %d vs %d reads, %+v", cutReads, source.reads, all)
	}
	inRange, err := reader.Find(ctx, target, "msg_u7", created("msg_u7").Add(-time.Second))
	if err != nil || !inRange.Found {
		t.Fatalf("in range = %+v, %v", inRange, err)
	}

	source.gone = true
	gone, err := reader.Find(ctx, target, "msg_u1", time.Time{})
	if err != nil || !gone.Gone || gone.Found {
		t.Fatalf("gone = %+v, %v", gone, err)
	}
	page, err := reader.Page(ctx, target, "", 20, 0)
	if err != nil || page.Unavailable == nil || page.Unavailable.Code != history.ReadFailed {
		t.Fatalf("gone page = %+v, %v", page, err)
	}
}

func TestBadCursor(t *testing.T) {
	reader := readerOver(loadSource(t, "session.json"))
	if _, err := reader.Page(context.Background(), target, "not-a-cursor", 20, 0); !errors.Is(err, history.ErrBadCursor) {
		t.Fatalf("garbage = %v", err)
	}
	stale := encodeCursor(cursor{Page: "", From: "msg_never_there"})
	if _, err := reader.Page(context.Background(), target, stale, 20, 0); !errors.Is(err, history.ErrBadCursor) {
		t.Fatalf("stale = %v", err)
	}
}

func TestNewerRecordsDoNotMoveACursor(t *testing.T) {
	source := loadSource(t, "session.json")
	reader := readerOver(source)
	first, err := reader.Page(context.Background(), target, "", 2, 0)
	if err != nil || len(first.Turns) != 2 || first.NextCursor == "" {
		t.Fatalf("first = %+v, %v", first, err)
	}
	// The worker moves on: new records are appended after the first page.
	source.records = append(source.records,
		json.RawMessage(`{"id":"msg_u9","time":{"created":1792279999000},"text":"later","type":"user"}`),
		json.RawMessage(`{"id":"msg_i9","time":{"created":1792279999500},"type":"idle","outcome":"succeeded"}`))
	second, err := reader.Page(context.Background(), target, first.NextCursor, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(second.Turns); !reflect.DeepEqual(got, []string{"msg_u6", "msg_u5", "msg_u3", "msg_u2", "msg_u1"}) {
		t.Fatalf("second = %v", got)
	}
}
