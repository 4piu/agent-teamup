package copilothistory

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

const sid = "5a5a5a5a-1111-4222-8333-444444444444"

var base = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

type rec struct {
	Type      string `json:"type"`
	Data      any    `json:"data"`
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
}

func line(typ string, at int, data any) string {
	b, err := json.Marshal(rec{Type: typ, Data: data, ID: fmt.Sprintf("evt-%s-%d", typ, at), Timestamp: base.Add(time.Duration(at) * time.Second).Format("2006-01-02T15:04:05.000Z")})
	if err != nil {
		panic(err)
	}
	return string(b) + "\n"
}

type m map[string]any

func userLine(n int, content string) string {
	return line("user.message", n*10, m{"content": content, "messageId": fmt.Sprintf("msg-%d", n), "interactionId": fmt.Sprintf("int-%d", n)})
}

func assistantLine(n int, content, phase string, tools ...string) string {
	reqs := []m{}
	for _, id := range tools {
		reqs = append(reqs, m{"toolCallId": id})
	}
	d := m{"messageId": fmt.Sprintf("am-%d-%s", n, phase), "content": content, "toolRequests": reqs, "interactionId": fmt.Sprintf("int-%d", n)}
	if phase != "" {
		d["phase"] = phase
	}
	return line("assistant.message", n*10+1, d)
}

func startLine(n int, id, name string) string {
	return line("tool.execution_start", n*10+2, m{"toolCallId": id, "toolName": name, "arguments": m{"x": 1}})
}

func doneLine(n int, id string, ok bool, content string) string {
	return line("tool.execution_complete", n*10+3, m{"toolCallId": id, "success": ok, "interactionId": fmt.Sprintf("int-%d", n), "result": m{"content": content}, "shellExecution": m{"exitCode": 3}})
}

// simple is one finished interaction.
func simple(n int) string {
	return userLine(n, fmt.Sprintf("prompt %d", n)) +
		line("assistant.turn_start", n*10, m{"turnId": "0"}) +
		assistantLine(n, fmt.Sprintf("answer %d", n), "final_answer") +
		line("assistant.turn_end", n*10+4, m{"turnId": "0"})
}

func setup(t *testing.T, content string) (*Reader, history.Target, string) {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, "session-state", sid)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return New(func() string { return home }), history.Target{NativeSessionID: sid}, path
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func page(t *testing.T, r *Reader, tg history.Target, cursor string, limit int) history.Page {
	t.Helper()
	p, err := r.Page(context.Background(), tg, cursor, limit, 0)
	if err != nil {
		t.Fatal(err)
	}
	if p.Unavailable != nil {
		t.Fatalf("unavailable: %+v", p.Unavailable)
	}
	return p
}

func kinds(turn history.Turn) []history.ItemKind {
	var out []history.ItemKind
	for _, it := range turn.Items {
		out = append(out, it.Kind)
	}
	return out
}

func TestFixtureOnboardingAndWake(t *testing.T) {
	r, tg, _ := setup(t, fixture(t, "onboarding-then-wake.jsonl"))
	p := page(t, r, tg, "", 0)
	if len(p.Turns) != 2 || p.NextCursor != "" {
		t.Fatalf("turns=%d next=%q", len(p.Turns), p.NextCursor)
	}
	wake, onboarding := p.Turns[0], p.Turns[1]
	if wake.Key != "019a45ec-0dab-4d92-9137-341ff4ba7f33" || wake.NativeTurnID != "6d99a542-2381-4b48-a3ca-2a76b581fd61" {
		t.Fatalf("wake ids: %+v", wake)
	}
	if got, want := wake.Inputs[0].Keys, []string{"inp_ws80bzwtcaxwec69t2g4n35ayc", "6d99a542-2381-4b48-a3ca-2a76b581fd61"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("keys %v", got)
	}
	// prompt, tool call joined with its result, then the empty final answer.
	if got, want := kinds(wake), []history.ItemKind{history.KindPrompt, history.KindTool, history.KindEmptyReply}; !reflect.DeepEqual(got, want) {
		t.Fatalf("kinds %v", got)
	}
	tool := wake.Items[1].Tool
	if tool.Name != "teamup-reply" || tool.Status != "completed" || tool.Arguments == nil || tool.Result == nil {
		t.Fatalf("tool %+v", tool)
	}
	if wake.Items[2].Derived || wake.Running || wake.EndedAt == nil || wake.NativeTerminal != "" {
		t.Fatalf("wake end: %+v", wake)
	}
	if got, want := kinds(onboarding), []history.ItemKind{history.KindPrompt, history.KindTool, history.KindAssistant}; !reflect.DeepEqual(got, want) {
		t.Fatalf("onboarding kinds %v", got)
	}
	if onboarding.Items[2].Text.Text != "READY" || len(onboarding.Inputs[0].Keys) != 1 {
		t.Fatalf("onboarding %+v", onboarding)
	}
}

func TestPagingWalkEqualsReverseOfFullParse(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(line("session.start", 0, m{}))
	for n := 1; n <= 57; n++ {
		sb.WriteString(line("model.messages_snapshot", n*10, m{"blob": strings.Repeat("x", 3000)}))
		sb.WriteString(simple(n))
	}
	r, tg, _ := setup(t, sb.String())
	full := page(t, r, tg, "", 1000)
	if len(full.Turns) != 57 || full.NextCursor != "" || full.Turns[0].Key != "int-57" || full.Turns[56].Key != "int-1" {
		t.Fatalf("full parse: %d %q", len(full.Turns), full.NextCursor)
	}
	for _, limit := range []int{1, 7, 20, 57, 58} {
		var walked []history.Turn
		cursor := ""
		for pages := 0; ; pages++ {
			p := page(t, r, tg, cursor, limit)
			walked = append(walked, p.Turns...)
			if p.NextCursor == "" {
				break
			}
			if pages > 100 {
				t.Fatal("cursor walk does not end")
			}
			cursor = p.NextCursor
		}
		if !reflect.DeepEqual(walked, full.Turns) {
			t.Fatalf("limit %d: walk differs from the full parse", limit)
		}
	}
}

func TestUnterminatedLastLineIgnored(t *testing.T) {
	content := simple(1) + userLine(2, "prompt 2")
	r, tg, path := setup(t, content+`{"type":"assistant.message","data":{"content":"half`)
	p := page(t, r, tg, "", 10)
	if len(p.Turns) != 2 || len(p.Turns[0].Items) != 1 || !p.Turns[0].Running {
		t.Fatalf("%+v", p.Turns[0])
	}
	// An unterminated user.message is not a turn either.
	if err := os.WriteFile(path, []byte(simple(1)+strings.TrimSuffix(userLine(2, "p"), "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	p = page(t, r, tg, "", 10)
	if len(p.Turns) != 1 || p.Turns[0].Key != "int-1" || p.Turns[0].Running {
		t.Fatalf("%+v", p.Turns)
	}
	// An older turn is never Running, even without an end record.
	if err := os.WriteFile(path, []byte(userLine(1, "a")+simple(2)), 0o600); err != nil {
		t.Fatal(err)
	}
	p = page(t, r, tg, "", 10)
	if len(p.Turns) != 2 || p.Turns[1].Running || p.Turns[1].EndedAt != nil {
		t.Fatalf("%+v", p.Turns[1])
	}
}

func TestTornLineSkipped(t *testing.T) {
	content := simple(1) + userLine(2, "prompt 2") + "{\"type\":\"assistant.message\",\"data\":{\"con\n" + "garbage\n\n" + assistantLine(2, "answer 2", "final_answer")
	r, tg, _ := setup(t, content)
	p := page(t, r, tg, "", 10)
	if len(p.Turns) != 2 || !reflect.DeepEqual(kinds(p.Turns[0]), []history.ItemKind{history.KindPrompt, history.KindAssistant}) {
		t.Fatalf("%+v", p.Turns)
	}
}

func TestMissingFileIsUnavailable(t *testing.T) {
	home := t.TempDir()
	r := New(func() string { return home })
	tg := history.Target{NativeSessionID: sid}
	p, err := r.Page(context.Background(), tg, "", 20, 0)
	if err != nil || p.Unavailable == nil || p.Unavailable.Code != history.FileMissing || len(p.Turns) != 0 {
		t.Fatalf("%+v %v", p, err)
	}
	f, err := r.Find(context.Background(), tg, "inp_x", time.Time{})
	if err != nil || f.Unavailable == nil || f.Unavailable.Code != history.FileMissing || f.Found {
		t.Fatalf("%+v %v", f, err)
	}
	if _, err := r.Item(context.Background(), tg, "int-1", "x", 100); err == nil || errors.Is(err, history.ErrItemNotFound) {
		t.Fatalf("item on a missing file: %v", err)
	}
	p, _ = r.Page(context.Background(), history.Target{NativeSessionID: "../x"}, "", 20, 0)
	if p.Unavailable == nil || p.Unavailable.Code != history.ReadFailed {
		t.Fatalf("%+v", p)
	}
}

func TestRunningTool(t *testing.T) {
	r, tg, _ := setup(t, fixture(t, "running-tool.jsonl"))
	turn := page(t, r, tg, "", 10).Turns[0]
	if !turn.Running || turn.EndedAt != nil || turn.Items[1].Tool.Status != "running" || turn.Items[1].Tool.Result != nil {
		t.Fatalf("%+v", turn)
	}
}

func TestAbortCancelsTurn(t *testing.T) {
	r, tg, _ := setup(t, fixture(t, "aborted.jsonl"))
	turn := page(t, r, tg, "", 10).Turns[0]
	if got, want := kinds(turn), []history.ItemKind{history.KindPrompt, history.KindTool, history.KindCancelled}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	if turn.Running || turn.EndedAt == nil || turn.Items[1].Tool.Status != "unknown" || turn.Items[2].Text.Text != "user_initiated" {
		t.Fatalf("%+v", turn)
	}
}

func TestSessionError(t *testing.T) {
	r, tg, _ := setup(t, userLine(1, "p")+line("session.error", 12, m{"message": "boom", "errorType": "model"}))
	turn := page(t, r, tg, "", 10).Turns[0]
	if turn.Running || turn.Items[1].Kind != history.KindError || turn.Items[1].Text.Text != "model: boom" {
		t.Fatalf("%+v", turn)
	}
}

func TestEmptyFinalAnswerOnly(t *testing.T) {
	// Empty content with tool requests is not an empty reply; without any it is.
	content := userLine(1, "p") + assistantLine(1, "", "", "call_1") + startLine(1, "call_1", "bash") + doneLine(1, "call_1", false, "bad") +
		assistantLine(1, "", "final_answer")
	r, tg, _ := setup(t, content)
	turn := page(t, r, tg, "", 10).Turns[0]
	if got, want := kinds(turn), []history.ItemKind{history.KindPrompt, history.KindTool, history.KindEmptyReply}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	tool := turn.Items[1].Tool
	if tool.Status != "failed" || tool.ExitCode == nil || *tool.ExitCode != 3 || turn.Items[2].Derived {
		t.Fatalf("%+v", tool)
	}
}

func TestBothMarkersExtracted(t *testing.T) {
	const inp = "inp_01234567890123456789abcdef"
	const chat = "chat_abcdefghijklmnopqrstuvwxyz"
	content := userLine(1, "[Teamup input "+inp+": 1 messages]\n\nbody\n[Teamup direct message "+chat+" from Owner]\nhello [Teamup input inp_inline00000000000000000000 in text")
	r, tg, _ := setup(t, content)
	keys := page(t, r, tg, "", 10).Turns[0].Inputs[0].Keys
	if want := []string{inp, chat, "msg-1"}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("%v", keys)
	}
}

func TestItemWholeAndTooLarge(t *testing.T) {
	big := strings.Repeat("é", 100) // 200 bytes
	content := userLine(1, "p") + assistantLine(1, "", "", "call_1") + startLine(1, "call_1", "bash") + doneLine(1, "call_1", true, big) + assistantLine(1, big, "final_answer")
	r, tg, _ := setup(t, content)
	ctx := context.Background()
	p, err := r.Page(ctx, tg, "", 10, 11)
	if err != nil {
		t.Fatal(err)
	}
	cut := p.Turns[0].Items[2].Text
	if !cut.Truncated || cut.Bytes != 200 || len(cut.Text) > 11 || !strings.HasPrefix(big, cut.Text) {
		t.Fatalf("%+v", cut)
	}
	it, err := r.Item(ctx, tg, "int-1", "am-1-final_answer", 1000)
	if err != nil || it.Text.Truncated || it.Text.Text != big {
		t.Fatalf("%+v %v", it, err)
	}
	it, err = r.Item(ctx, tg, "int-1", "call_1", 1000)
	if err != nil || it.Tool.Result.Text != big || it.Tool.Result.Truncated {
		t.Fatalf("%+v %v", it, err)
	}
	_, err = r.Item(ctx, tg, "int-1", "am-1-final_answer", 199)
	var tooLarge history.ItemTooLarge
	if !errors.As(err, &tooLarge) || tooLarge.Bytes != 200 || tooLarge.Budget != 199 {
		t.Fatalf("%v", err)
	}
	for _, c := range [][2]string{{"int-1", "nope"}, {"int-9", "call_1"}} {
		if _, err := r.Item(ctx, tg, c[0], c[1], 1000); !errors.Is(err, history.ErrItemNotFound) {
			t.Fatalf("%v: %v", c, err)
		}
	}
}

func TestFind(t *testing.T) {
	var sb strings.Builder
	for n := 1; n <= 5; n++ {
		content := fmt.Sprintf("[Teamup input inp_%026d: 1 messages]", n)
		sb.WriteString(userLine(n, content))
		if n < 5 {
			sb.WriteString(assistantLine(n, "a", "final_answer"))
		}
	}
	r, tg, _ := setup(t, sb.String())
	ctx := context.Background()
	key := func(n int) string { return fmt.Sprintf("inp_%026d", n) }

	f, err := r.Find(ctx, tg, key(2), time.Time{})
	if err != nil || !f.Found || f.NativeTurnID != "msg-2" || !f.Ended || f.EndedAt == nil || f.NativeTerminal != "" || f.Gone {
		t.Fatalf("%+v %v", f, err)
	}
	f, _ = r.Find(ctx, tg, key(5), time.Time{})
	if !f.Found || f.Ended || f.EndedAt != nil {
		t.Fatalf("running: %+v", f)
	}
	if f, _ = r.Find(ctx, tg, "msg-3", time.Time{}); !f.Found || f.NativeTurnID != "msg-3" {
		t.Fatalf("by message id: %+v", f)
	}
	if f, _ = r.Find(ctx, tg, "inp_missing", time.Time{}); f.Found || f.Unavailable != nil {
		t.Fatalf("not found: %+v", f)
	}
	// since: turn 3 began at base+30s. A key older than since is not looked for.
	since := base.Add(35 * time.Second)
	if f, _ = r.Find(ctx, tg, key(4), since); !f.Found {
		t.Fatalf("newer than since: %+v", f)
	}
	if f, _ = r.Find(ctx, tg, key(1), since); f.Found || f.Unavailable != nil {
		t.Fatalf("older than since: %+v", f)
	}
}

func TestBadCursor(t *testing.T) {
	content := simple(1) + simple(2) + simple(3)
	r, tg, _ := setup(t, content)
	good := page(t, r, tg, "", 1).NextCursor
	if good == "" {
		t.Fatal("no cursor")
	}
	for _, c := range []string{"x", "cp1:", "cp1:abc", "cp1:0", "cp1:-5", "cp1:99999999", "cp1:7", "7", "cp1:" + fmt.Sprint(len(simple(1))+3)} {
		if _, err := r.Page(context.Background(), tg, c, 5, 0); !errors.Is(err, history.ErrBadCursor) {
			t.Fatalf("%q: %v", c, err)
		}
	}
}

func TestContextCancelled(t *testing.T) {
	r, tg, _ := setup(t, simple(1))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Page(ctx, tg, "", 5, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
}

type countingReaderAt struct {
	io.ReaderAt
	n *atomic.Int64
}

func (c countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.ReaderAt.ReadAt(p, off)
	c.n.Add(int64(n))
	return n, err
}

func TestLargeFileNewestPageReadsASmallTail(t *testing.T) {
	const interactions = 700
	noise := line("model.messages_snapshot", 1, m{"blob": strings.Repeat("z", 70<<10)})
	home := t.TempDir()
	dir := filepath.Join(home, "session-state", sid)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= interactions; n++ {
		if _, err := io.WriteString(f, userLine(n, fmt.Sprintf("prompt %d", n))+noise+assistantLine(n, "answer", "final_answer")); err != nil {
			t.Fatal(err)
		}
	}
	st, _ := f.Stat()
	_ = f.Close()
	if st.Size() < 50_000_000 {
		t.Fatalf("fixture is only %d bytes", st.Size())
	}

	var read atomic.Int64
	r := New(func() string { return home })
	r.wrap = func(ra io.ReaderAt) io.ReaderAt { return countingReaderAt{ra, &read} }
	p := page(t, r, history.Target{NativeSessionID: sid}, "", 20)
	if len(p.Turns) != 20 || p.Turns[0].Key != fmt.Sprintf("int-%d", interactions) || p.NextCursor == "" {
		t.Fatalf("turns=%d next=%q", len(p.Turns), p.NextCursor)
	}
	// 21 interactions of about 72 KiB each (20 plus the peek) and block rounding.
	if got, limit := read.Load(), int64(2<<20); got > limit {
		t.Fatalf("a newest-20 page read %d bytes of %d (limit %d)", got, st.Size(), limit)
	}
	t.Logf("read %d of %d bytes", read.Load(), st.Size())

	// The oldest page still works through the cursor.
	read.Store(0)
	next := page(t, r, history.Target{NativeSessionID: sid}, p.NextCursor, 5)
	if len(next.Turns) != 5 || next.Turns[0].Key != fmt.Sprintf("int-%d", interactions-20) {
		t.Fatalf("%d %s", len(next.Turns), next.Turns[0].Key)
	}
	if read.Load() > 1<<20 {
		t.Fatalf("second page read %d bytes", read.Load())
	}
}

// The onboarding prompt names its correlation on its first line; the reader
// returns it as a key of the interaction.
func TestOnboardingMarkerIsAKeyOfTheInteraction(t *testing.T) {
	keys := markers("[Teamup onboarding teamup-copilot-onboarding:cmd_abc-DEF_1]\nCall the status tool.")
	if len(keys) != 1 || keys[0] != "teamup-copilot-onboarding:cmd_abc-DEF_1" {
		t.Fatalf("keys = %v", keys)
	}
	for _, text := range []string{
		"Call the status tool. [Teamup onboarding teamup-copilot-onboarding:cmd_x]", // not at the start of a line
		"[Teamup onboarding cmd_x]",
		"[Teamup onboarding teamup-copilot-onboarding:notacommand]",
	} {
		if got := markers(text); len(got) != 0 {
			t.Fatalf("%q gave keys %v", text, got)
		}
	}
}
