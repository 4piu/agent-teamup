package claudehistory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history"
)

const sessionID = "b5bb26b2-45c8-4607-9ddd-85c67290e225"

var t0 = time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)

func stamp(i int) string {
	return t0.Add(time.Duration(i) * time.Minute).Format("2006-01-02T15:04:05.000Z")
}

func enc(v map[string]any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func userRec(uuid, text, source string, i int) string {
	return enc(map[string]any{
		"type": "user", "uuid": uuid, "timestamp": stamp(i), "promptSource": source,
		"turnPosition": map[string]any{"promptIndex": 0, "turnIndex": i},
		"message":      map[string]any{"role": "user", "content": text},
	})
}

func asstRec(uuid string, i int, stop string, blocks ...map[string]any) string {
	var sr any
	if stop != "" {
		sr = stop
	}
	return enc(map[string]any{
		"type": "assistant", "uuid": uuid, "timestamp": stamp(i),
		"message": map[string]any{"role": "assistant", "model": "claude-x", "stop_reason": sr, "content": blocks},
	})
}

func textBlock(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

func toolUse(id, name string, input map[string]any) map[string]any {
	return map[string]any{"type": "tool_use", "id": id, "name": name, "input": input}
}

func toolResultRec(uuid, id, result string, isErr bool, i int) string {
	return enc(map[string]any{
		"type": "user", "uuid": uuid, "timestamp": stamp(i),
		"message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": id, "content": result, "is_error": isErr},
		}},
	})
}

func noise(i int) string {
	return enc(map[string]any{"type": "attachment", "uuid": fmt.Sprintf("att-%d", i), "attachment": map[string]any{"type": "date"}})
}

// store makes a configuration directory holding the session file.
func store(t *testing.T, content string) (*Reader, string) {
	t.Helper()
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "-some-project")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(proj, sessionID+".jsonl")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return New(func() string { return dir }), path
}

func lines(l ...string) string { return strings.Join(l, "\n") + "\n" }

var target = history.Target{NativeSessionID: sessionID}

func page(t *testing.T, r *Reader, cursor string, limit int) history.Page {
	t.Helper()
	p, err := r.Page(context.Background(), target, cursor, limit, 0)
	if err != nil {
		t.Fatal(err)
	}
	if p.Unavailable != nil {
		t.Fatalf("unavailable: %+v", p.Unavailable)
	}
	return p
}

func kinds(turn history.Turn) []history.ItemKind {
	var k []history.ItemKind
	for _, it := range turn.Items {
		k = append(k, it.Kind)
	}
	return k
}

func TestProbeInterruptFixture(t *testing.T) {
	data, err := os.ReadFile("testdata/probe-interrupt.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	r, _ := store(t, string(data))
	p := page(t, r, "", 0)
	if len(p.Turns) != 2 || p.NextCursor != "" {
		t.Fatalf("turns=%d cursor=%q", len(p.Turns), p.NextCursor)
	}
	b, a := p.Turns[0], p.Turns[1]
	if b.Key != "bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb" || a.Key != "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa" {
		t.Fatalf("keys %q %q", b.Key, a.Key)
	}
	if got := kinds(b); !reflect.DeepEqual(got, []history.ItemKind{history.KindPrompt, history.KindAssistant}) {
		t.Fatalf("B kinds %v", got)
	}
	if b.Running || b.Items[1].Text.Text != "queued" || b.Inputs[0].Self || b.Inputs[0].Keys[0] != b.Key {
		t.Fatalf("B = %+v", b)
	}
	if got := kinds(a); !reflect.DeepEqual(got, []history.ItemKind{history.KindPrompt, history.KindTool, history.KindCancelled}) {
		t.Fatalf("A kinds %v", got)
	}
	tool := a.Items[1].Tool
	if tool.Name != "Bash" || tool.Status != "failed" || tool.Result == nil || !strings.Contains(tool.Result.Text, "rejected") || !strings.Contains(tool.Arguments.Text, "sleep 25") {
		t.Fatalf("tool = %+v", tool)
	}
	if a.Running || a.NativeTerminal != "" || a.EndedAt == nil || len(a.Notes) != 1 || a.Notes[0] != "derived_boundary" {
		t.Fatalf("A = %+v", a)
	}
	if !strings.HasPrefix(a.Items[2].Text.Text, "[Request interrupted by user") {
		t.Fatalf("cancel text %q", a.Items[2].Text.Text)
	}
}

func syntheticTurns(n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		u := fmt.Sprintf("u-%03d", i)
		out = append(out, noise(i), userRec(u, "prompt "+u, "sdk", i),
			asstRec("a-"+u, i, "tool_use", toolUse("toolu_"+u, "Bash", map[string]any{"command": "echo " + u})),
			toolResultRec("r-"+u, "toolu_"+u, "out "+u, false, i),
			asstRec("b-"+u, i, "end_turn", textBlock("reply "+u)))
	}
	return out
}

func TestCursorWalkEqualsReverseFullParse(t *testing.T) {
	r, _ := store(t, lines(syntheticTurns(40)...))
	full := page(t, r, "", history.MaxPageTurns)
	if len(full.Turns) != 40 || full.NextCursor != "" {
		t.Fatalf("full turns=%d cursor=%q", len(full.Turns), full.NextCursor)
	}
	for i, turn := range full.Turns {
		if want := fmt.Sprintf("u-%03d", 39-i); turn.Key != want {
			t.Fatalf("turn %d key %q want %q", i, turn.Key, want)
		}
	}
	var walked []history.Turn
	cursor, pages := "", 0
	for {
		p := page(t, r, cursor, 7)
		if len(p.Turns) == 0 {
			t.Fatal("empty page in the middle of a walk")
		}
		walked = append(walked, p.Turns...)
		pages++
		if p.NextCursor == "" {
			break
		}
		cursor = p.NextCursor
	}
	if pages != 6 {
		t.Fatalf("pages = %d", pages)
	}
	if !reflect.DeepEqual(walked, full.Turns) {
		t.Fatal("walk differs from the full parse")
	}
	// Only the newest turn of the file can be running, and it is not.
	for _, turn := range walked {
		if turn.Running {
			t.Fatalf("%s running", turn.Key)
		}
	}
}

func TestBadCursor(t *testing.T) {
	r, path := store(t, lines(syntheticTurns(3)...))
	st, _ := os.Stat(path)
	for _, c := range []string{"abc", "-4", "0", "7", fmt.Sprint(st.Size() + 10)} {
		if _, err := r.Page(context.Background(), target, c, 5, 0); !errors.Is(err, history.ErrBadCursor) {
			t.Errorf("cursor %q: err = %v", c, err)
		}
	}
}

func TestTornAndUnterminatedLines(t *testing.T) {
	good := syntheticTurns(4)
	torn := `{"parentUuid":"x","message":{"model":"claude-opus-5-5","id":"msg_1","content":[{"type":"text","text":"cut` +
		userRec("u-torn", "never", "sdk", 99)
	file := lines(good[:7]...) + torn + "\n" + lines(good[7:]...) +
		userRec("u-unfinished", "still being written", "sdk", 50) // no newline
	r, _ := store(t, file)
	p := page(t, r, "", 10)
	if len(p.Turns) != 4 {
		t.Fatalf("turns = %d", len(p.Turns))
	}
	if p.Turns[0].Key != "u-003" || p.Turns[0].Running {
		t.Fatalf("newest = %s running=%v", p.Turns[0].Key, p.Turns[0].Running)
	}
	for _, turn := range p.Turns {
		if turn.Key == "u-torn" || turn.Key == "u-unfinished" {
			t.Fatalf("read %s", turn.Key)
		}
	}
	// Find: the unterminated line is not a finding, and says it cannot tell.
	f, err := r.Find(context.Background(), target, "u-unfinished", time.Time{})
	if err != nil || f.Found || f.Unavailable == nil {
		t.Fatalf("find unterminated = %+v %v", f, err)
	}
	// An unreadable line that holds the key: cannot tell either.
	f, _ = r.Find(context.Background(), target, "u-torn", time.Time{})
	if f.Found || f.Unavailable == nil {
		t.Fatalf("find torn = %+v", f)
	}
	f, _ = r.Find(context.Background(), target, "u-absent", time.Time{})
	if f.Found || f.Unavailable != nil {
		t.Fatalf("find absent = %+v", f)
	}
}

func TestOnlyUnterminatedLine(t *testing.T) {
	r, _ := store(t, userRec("u-1", "x", "sdk", 1))
	p, err := r.Page(context.Background(), target, "", 5, 0)
	if err != nil || p.Unavailable == nil || p.Unavailable.Code != history.ReadFailed {
		t.Fatalf("page = %+v %v", p, err)
	}
	r, _ = store(t, "")
	p, err = r.Page(context.Background(), target, "", 5, 0)
	if err != nil || p.Unavailable != nil || len(p.Turns) != 0 {
		t.Fatalf("empty file page = %+v %v", p, err)
	}
}

func TestMissingFile(t *testing.T) {
	dir := t.TempDir()
	for name, r := range map[string]*Reader{
		"no file":      New(func() string { return dir }),
		"no directory": New(func() string { return "" }),
		"unusable id":  New(func() string { return dir }),
	} {
		tg := target
		if name == "unusable id" {
			tg.NativeSessionID = "../x"
		}
		p, err := r.Page(context.Background(), tg, "", 5, 0)
		if err != nil || p.Unavailable == nil || p.Unavailable.Code != history.FileMissing || len(p.Turns) != 0 {
			t.Errorf("%s: page = %+v %v", name, p, err)
		}
		f, err := r.Find(context.Background(), tg, "k", time.Time{})
		if err != nil || f.Found || f.Unavailable == nil || f.Unavailable.Code != history.FileMissing {
			t.Errorf("%s: find = %+v %v", name, f, err)
		}
		if _, err := r.Item(context.Background(), tg, "k", "i", 10); err == nil {
			t.Errorf("%s: item succeeded", name)
		}
	}
}

func TestToolRunningAndCompleted(t *testing.T) {
	use := asstRec("a1", 1, "tool_use", toolUse("t1", "Bash", map[string]any{"command": "sleep 9"}))
	head := []string{userRec("u1", "go", "sdk", 1)}

	cases := []struct {
		name    string
		tail    []string
		running bool
		status  string
	}{
		{"tool_use without result", []string{use}, true, "running"},
		{"result, model not yet answered", []string{use, toolResultRec("r1", "t1", "ok", false, 2)}, true, "completed"},
		{"answered", []string{use, toolResultRec("r1", "t1", "ok", false, 2), asstRec("b1", 3, "end_turn", textBlock("done"))}, false, "completed"},
		{"errored result", []string{use, toolResultRec("r1", "t1", "bad", true, 2), asstRec("b1", 3, "end_turn", textBlock("done"))}, false, "failed"},
		{"prompt only", nil, true, ""},
		{"unfinished streaming record", []string{asstRec("a2", 2, "", textBlock("part"))}, true, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, _ := store(t, lines(append(append([]string{}, head...), c.tail...)...))
			turn := page(t, r, "", 5).Turns[0]
			if turn.Running != c.running {
				t.Fatalf("running = %v", turn.Running)
			}
			if c.status != "" && turn.Items[1].Tool.Status != c.status {
				t.Fatalf("status = %q", turn.Items[1].Tool.Status)
			}
		})
	}

	t.Run("older turn with an unmatched call is unknown, not running", func(t *testing.T) {
		r, _ := store(t, lines(userRec("u1", "go", "sdk", 1), use,
			userRec("u2", "next", "sdk", 5), asstRec("b2", 6, "end_turn", textBlock("hi"))))
		p := page(t, r, "", 5)
		if p.Turns[0].Running || p.Turns[1].Running || p.Turns[1].Items[1].Tool.Status != "unknown" {
			t.Fatalf("turns = %+v", p.Turns)
		}
	})
}

func TestSelfEmptyReplyAndError(t *testing.T) {
	synthetic := enc(map[string]any{
		"type": "assistant", "uuid": "s1", "timestamp": stamp(4), "isApiErrorMessage": true, "error": "rate_limit",
		"message": map[string]any{"role": "assistant", "model": "<synthetic>", "stop_reason": "stop_sequence",
			"content": []any{textBlock("You've hit your session limit")}},
	})
	noResponse := enc(map[string]any{
		"type": "assistant", "uuid": "s0", "timestamp": stamp(2),
		"message": map[string]any{"role": "assistant", "model": "<synthetic>", "stop_reason": "stop_sequence",
			"content": []any{textBlock("No response requested.")}},
	})
	r, _ := store(t, lines(
		userRec("u1", "<task-notification>x</task-notification>", "system", 1),
		asstRec("a1", 1, "end_turn", map[string]any{"type": "thinking", "thinking": ""}),
		noResponse,
		userRec("u2", "wake", "sdk", 3),
		synthetic,
		userRec("u3", "silent", "sdk", 5),
		userRec("u4", "text", "sdk", 6),
		asstRec("a4", 6, "end_turn", map[string]any{"type": "thinking", "thinking": ""}),
	))
	p := page(t, r, "", 10)
	if len(p.Turns) != 4 {
		t.Fatalf("turns = %d", len(p.Turns))
	}
	u4, u3, u2, u1 := p.Turns[0], p.Turns[1], p.Turns[2], p.Turns[3]
	if !u1.Inputs[0].Self || u2.Inputs[0].Self {
		t.Fatal("self marking wrong")
	}
	if got := kinds(u1); !reflect.DeepEqual(got, []history.ItemKind{history.KindPrompt, history.KindEmptyReply}) || !u1.Items[1].Derived {
		t.Fatalf("u1 items %v", u1.Items)
	}
	if got := kinds(u2); !reflect.DeepEqual(got, []history.ItemKind{history.KindPrompt, history.KindError}) || u2.Items[1].Text.Text != "You've hit your session limit" {
		t.Fatalf("u2 items %v", u2.Items)
	}
	// No assistant record at all: nothing says the reply was empty.
	if got := kinds(u3); !reflect.DeepEqual(got, []history.ItemKind{history.KindPrompt}) || u3.Running {
		t.Fatalf("u3 = %+v", u3)
	}
	if got := kinds(u4); len(got) != 2 || got[1] != history.KindEmptyReply || u4.Running {
		t.Fatalf("u4 = %+v", u4)
	}
}

func TestItemWholeAndTooLarge(t *testing.T) {
	long := strings.Repeat("é", 3000) // 6000 bytes
	r, _ := store(t, lines(
		userRec("u1", "go", "sdk", 1),
		asstRec("a1", 1, "tool_use", toolUse("t1", "Bash", map[string]any{"command": "ls"})),
		toolResultRec("r1", "t1", long, false, 2),
		asstRec("b1", 3, "end_turn", textBlock(long)),
		userRec("u2", "again", "sdk", 4),
		asstRec("b2", 5, "end_turn", textBlock("ok")),
	))
	ctx := context.Background()
	p, err := r.Page(ctx, target, "", 5, 100)
	if err != nil {
		t.Fatal(err)
	}
	old := p.Turns[1]
	if got := old.Items[2].Text; !got.Truncated || got.Bytes != 6000 || len(got.Text) > 100 {
		t.Fatalf("preview = %+v", got)
	}
	it, err := r.Item(ctx, target, "u1", old.Items[2].ID, 1<<20)
	if err != nil || it.Text.Truncated || it.Text.Text != long {
		t.Fatalf("item = %+v %v", it, err)
	}
	tool, err := r.Item(ctx, target, "u1", old.Items[1].ID, 1<<20)
	if err != nil || tool.Tool.Result.Truncated || tool.Tool.Result.Text != long || tool.Tool.Status != "completed" {
		t.Fatalf("tool = %+v %v", tool, err)
	}
	_, err = r.Item(ctx, target, "u1", old.Items[2].ID, 1000)
	var big history.ItemTooLarge
	if !errors.As(err, &big) || big.Bytes != 6000 || big.Budget != 1000 {
		t.Fatalf("err = %v", err)
	}
	if _, err := r.Item(ctx, target, "u1", "nope", 1<<20); !errors.Is(err, history.ErrItemNotFound) {
		t.Fatalf("err = %v", err)
	}
	if _, err := r.Item(ctx, target, "nope", old.Items[0].ID, 1<<20); !errors.Is(err, history.ErrItemNotFound) {
		t.Fatalf("err = %v", err)
	}
	// The newest turn's item is read without running into the older turn.
	it, err = r.Item(ctx, target, "u2", "b2#0", 100)
	if err != nil || it.Text.Text != "ok" {
		t.Fatalf("item = %+v %v", it, err)
	}
}

func TestFind(t *testing.T) {
	r, _ := store(t, lines(syntheticTurns(10)...)+lines(userRec("u-run", "now", "sdk", 20)))
	ctx := context.Background()

	f, err := r.Find(ctx, target, "u-005", time.Time{})
	if err != nil || !f.Found || !f.Ended || f.EndedAt == nil || f.Unavailable != nil {
		t.Fatalf("found = %+v %v", f, err)
	}
	f, _ = r.Find(ctx, target, "u-run", time.Time{})
	if !f.Found || f.Ended {
		t.Fatalf("running = %+v", f)
	}
	f, _ = r.Find(ctx, target, "u-missing", time.Time{})
	if f.Found || f.Unavailable != nil {
		t.Fatalf("missing = %+v", f)
	}
	// A bound after the turn: scanned back to it and not found there.
	f, _ = r.Find(ctx, target, "u-002", t0.Add(6*time.Minute))
	if f.Found || f.Unavailable != nil {
		t.Fatalf("since = %+v", f)
	}
	f, _ = r.Find(ctx, target, "u-008", t0.Add(6*time.Minute))
	if !f.Found {
		t.Fatalf("inside since = %+v", f)
	}
}

func TestFindSinceStopsScanning(t *testing.T) {
	var turns []string
	for i := 0; i < 400; i++ {
		u := fmt.Sprintf("u-%03d", i)
		turns = append(turns, userRec(u, "p", "sdk", i), asstRec("a-"+u, i, "end_turn", textBlock(strings.Repeat("x", 8000))))
	}
	r, path := store(t, lines(turns...))
	st, _ := os.Stat(path)
	var read atomic.Int64
	r.wrap = func(ra io.ReaderAt) io.ReaderAt { return &counting{ra, &read} }
	f, _ := r.Find(context.Background(), target, "u-000", t0.Add(390*time.Minute))
	if f.Found || f.Unavailable != nil {
		t.Fatalf("find = %+v", f)
	}
	if read.Load() > st.Size()/10 {
		t.Fatalf("read %d of %d bytes", read.Load(), st.Size())
	}
}

type counting struct {
	io.ReaderAt
	n *atomic.Int64
}

func (c *counting) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.ReaderAt.ReadAt(p, off)
	c.n.Add(int64(n))
	return n, err
}

func TestLargeFileReadsSmallTail(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a 50 MB file")
	}
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "p")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(proj, sessionID+".jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	blob := strings.Repeat("0123456789abcdef", 1024) // 16 KiB
	for i := 0; i < 2000; i++ {
		u := fmt.Sprintf("u-%04d", i)
		for _, l := range []string{
			userRec(u, "prompt "+u, "sdk", i),
			asstRec("a-"+u, i, "tool_use", toolUse("t-"+u, "Bash", map[string]any{"command": "x"})),
			toolResultRec("r-"+u, "t-"+u, blob, false, i),
			noise(i),
			asstRec("b-"+u, i, "end_turn", textBlock("reply "+blob)),
		} {
			if _, err := f.WriteString(l + "\n"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(path)
	if st.Size() < 50<<20 {
		t.Fatalf("file is only %d bytes", st.Size())
	}

	var read atomic.Int64
	r := New(func() string { return dir })
	r.wrap = func(ra io.ReaderAt) io.ReaderAt { return &counting{ra, &read} }
	p, err := r.Page(context.Background(), target, "", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Turns) != 20 || p.Turns[0].Key != "u-1999" || p.Turns[19].Key != "u-1980" || p.NextCursor == "" {
		t.Fatalf("page = %d turns, cursor %q", len(p.Turns), p.NextCursor)
	}
	// 21 turns of about 33 KB, plus block rounding: far below the file size.
	if got := read.Load(); got > 2<<20 {
		t.Fatalf("read %d bytes of %d", got, st.Size())
	}
	t.Logf("read %d of %d bytes", read.Load(), st.Size())

	read.Store(0)
	next, err := r.Page(context.Background(), target, p.NextCursor, 20, 0)
	if err != nil || next.Turns[0].Key != "u-1979" {
		t.Fatalf("next = %v %v", next.Turns[0].Key, err)
	}
	if got := read.Load(); got > 2<<20 {
		t.Fatalf("second page read %d bytes", got)
	}
}

// The fixture has the record shapes of Claude 2.1.302 for a command taken into a running turn: a queued_command
// attachment and a queue-operation remove/absorbed_mid_turn naming the command, and no user record for it. Text and
// ids are replaced. Turn u-A has ended; turn u-B is the last one and still running.
const (
	absorbedIntoEnded   = "4ed2d09a-2805-5ccb-9a18-5d97bc39bfa7"
	absorbedIntoRunning = "983ec949-7742-5dea-af89-c650666bebfc"
)

func absorbedStore(t *testing.T) *Reader {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "absorbed-mid-turn.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	r, _ := store(t, string(data))
	return r
}

func TestFindAbsorbedCommandReportsItsAbsorbingTurn(t *testing.T) {
	r := absorbedStore(t)
	ctx := context.Background()
	ended, err := r.Find(ctx, target, absorbedIntoEnded, time.Time{})
	if err != nil || !ended.Found || ended.AbsorbedInto != "u-A" || !ended.Ended || ended.EndedAt == nil || ended.Unavailable != nil {
		t.Fatalf("absorbed into an ended turn = %+v %v", ended, err)
	}
	running, err := r.Find(ctx, target, absorbedIntoRunning, time.Time{})
	if err != nil || !running.Found || running.AbsorbedInto != "u-B" || running.Ended || running.Unavailable != nil {
		t.Fatalf("absorbed into a running turn = %+v %v", running, err)
	}
	// The absorbing turn began long before the command was submitted: the since bound does not hide it.
	late, err := r.Find(ctx, target, absorbedIntoEnded, time.Date(2026, 10, 19, 7, 24, 30, 0, time.UTC))
	if err != nil || !late.Found || late.AbsorbedInto != "u-A" {
		t.Fatalf("with a since after the turn began = %+v %v", late, err)
	}
}

func TestFindLeavesOtherKeysAsTheyWere(t *testing.T) {
	r := absorbedStore(t)
	ctx := context.Background()
	if got, err := r.Find(ctx, target, "44444444-2805-5ccb-9a18-5d97bc39bfa7", time.Time{}); err != nil || got.Found || got.AbsorbedInto != "" || got.Unavailable != nil {
		t.Fatalf("a key nothing mentions = %+v %v", got, err)
	}
	if got, err := r.Find(ctx, target, "u-A", time.Time{}); err != nil || !got.Found || got.AbsorbedInto != "" || !got.Ended {
		t.Fatalf("a key with a user record = %+v %v", got, err)
	}
	// A queue operation that is not an absorption of this command is not one.
	other := strings.Replace(mustRead(t, "testdata/absorbed-mid-turn.jsonl"), `"reason":"absorbed_mid_turn"`, `"reason":"dequeued"`, -1)
	r2, _ := store(t, other)
	if got, _ := r2.Find(ctx, target, absorbedIntoEnded, time.Time{}); got.Found {
		t.Fatalf("a removal for another reason was taken as an absorption: %+v", got)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// FindMany answers like Find for each key, while scanning the transcript once however many keys are asked for.
func TestFindManyAnswersLikeFindWithOneScan(t *testing.T) {
	r := absorbedStore(t)
	ctx := context.Background()
	keys := []string{absorbedIntoEnded, absorbedIntoRunning, "u-A", "44444444-2805-5ccb-9a18-5d97bc39bfa7"}
	var single int64
	var read atomic.Int64
	r.wrap = func(ra io.ReaderAt) io.ReaderAt { return &counting{ra, &read} }
	want := map[string]history.Finding{}
	for _, key := range keys {
		before := read.Load()
		got, err := r.Find(ctx, target, key, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		want[key] = got
		single += read.Load() - before
	}
	before := read.Load()
	got, err := r.FindMany(ctx, target, keys, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	many := read.Load() - before
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("FindMany = %+v, want %+v", got, want)
	}
	if many >= single {
		t.Fatalf("FindMany read %d bytes, four Finds read %d: it did not scan once", many, single)
	}
	// The scan itself is pinned directly: one backward pass for all keys, four for four separate Finds.
	var scans atomic.Int64
	r.onScan = func() { scans.Add(1) }
	if _, err := r.FindMany(ctx, target, keys, time.Time{}); err != nil || scans.Load() != 1 {
		t.Fatalf("FindMany made %d backward scans for %d keys: %v", scans.Load(), len(keys), err)
	}
	scans.Store(0)
	for _, key := range keys {
		if _, err := r.Find(ctx, target, key, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	if scans.Load() != int64(len(keys)) {
		t.Fatalf("the hook counted %d scans for %d separate Finds", scans.Load(), len(keys))
	}
}
