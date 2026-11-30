package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

const agSubject = "test-antigravity"

func agRead(t *testing.T, path string, q adapter.HistoryQuery) adapter.HistoryPage {
	t.Helper()
	p, err := ReadJSONL(context.Background(), path, "antigravity", agSubject, q)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAntigravityRecordedHistory(t *testing.T) {
	p := agRead(t, "testdata/antigravity-history-0.jsonl", adapter.HistoryQuery{})
	wantIDs := []string{"s1", "s2", "s3", "s4:0", "s4:1", "s8:0"}
	if got := agIDs(p); !slices.Equal(got, wantIDs) {
		t.Fatalf("got IDs %v, want %v", got, wantIDs)
	}
	for i, want := range []struct{ kind, text string }{
		{"prompt", "[person's prompt]"}, {"prompt", "[landed Teamup mail]"}, {"reply", "[assistant reply]"},
	} {
		got := p.Items[i]
		if got.Kind != want.kind || got.Text != want.text || got.TextBytes != len(want.text) {
			t.Errorf("item %d: %+v", i, got)
		}
	}
	for i, want := range []struct{ name, summary, input, status, output string }{
		{"run_command", "printf '[redacted]'", `{"CommandLine":"printf '[redacted]'\n[second line]","WaitMsBeforeAsync":100,"BypassSandbox":false,"toolSummary":"[command summary]"}`, "done", "[command output]"},
		{"mcp_teamup_read_instructions", "mcp_teamup_read_instructions", `{"room":true,"toolSummary":"[tool summary]"}`, "failed", "[tool error]"},
		{"mcp_teamup_read_instructions", "mcp_teamup_read_instructions", `{"room":true,"toolSummary":"[tool summary]"}`, "running", ""},
	} {
		got := p.Items[i+3]
		if got.Kind != "tool" || got.Tool == nil {
			t.Fatalf("item %d: %+v", i+3, got)
		}
		tool := *got.Tool
		if tool.Name != want.name || tool.Summary != want.summary || tool.Input != want.input || tool.Status != want.status || tool.Output != want.output ||
			tool.InputBytes != len(want.input) || tool.OutputBytes != len(want.output) {
			t.Errorf("item %d: %+v, want %+v", i+3, tool, want)
		}
	}
	for i, second := range []int{1, 2, 3, 4, 4, 8} {
		want := time.Date(2026, 11, 30, 15, 0, second, 0, time.UTC)
		if !p.Items[i].At.Equal(want) {
			t.Errorf("item %d: at = %v, want %v", i, p.Items[i].At, want)
		}
	}
}

func agIDs(p adapter.HistoryPage) []string {
	var ids []string
	for _, item := range p.Items {
		ids = append(ids, item.ID)
	}
	return ids
}

func agFile(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func agAppend(t *testing.T, path, data string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.WriteString(data)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if writeErr != nil {
		t.Fatal(writeErr)
	}
}

func agCall(step, count int) string {
	calls := strings.TrimSuffix(strings.Repeat(`{"name":"test_tool","args":{}},`, count), ",")
	return fmt.Sprintf("{\"type\":\"PLANNER_RESPONSE\",\"step_index\":%d,\"tool_calls\":[%s]}\n", step, calls)
}

const agResult = `{"type":"GENERIC","status":"DONE","content":"[output]"}` + "\n"

func TestAntigravityPagesKeepGroupsTogether(t *testing.T) {
	var data strings.Builder
	var want []string
	for step := 0; step < 120; step += 3 {
		data.WriteString(agCall(step, 3))
		data.WriteString(strings.Repeat(agResult, 3))
		for i := range 3 {
			want = append(want, fmt.Sprintf("s%d:%d", step, i))
		}
	}
	path := agFile(t, data.String())
	newest := agRead(t, path, adapter.HistoryQuery{})
	if newest.Older == "" {
		t.Fatal("expected an older page")
	}
	older := agRead(t, path, adapter.HistoryQuery{Before: newest.Older})
	for _, p := range []adapter.HistoryPage{newest, older} {
		raw, err := json.Marshal(p.Items)
		if err != nil || len(raw) > pageBudget || len(p.Items) > 100 || len(p.Items)%3 != 0 {
			t.Fatalf("page split a group or exceeded a bound: %d items, %d bytes, %v", len(p.Items), len(raw), err)
		}
		for _, item := range p.Items {
			if item.Tool == nil || item.Tool.Name != "test_tool" || item.Tool.Status != "done" || item.Tool.Output != "[output]" {
				t.Fatalf("item not paired: %+v", item)
			}
		}
	}
	if got := append(agIDs(older), agIDs(newest)...); older.Older != "" || !slices.Equal(got, want) {
		t.Fatalf("incomplete coverage: %v", got)
	}

	first := agRead(t, path, adapter.HistoryQuery{After: cursor(agSubject, 0)})
	last := agRead(t, path, adapter.HistoryQuery{After: first.Newer})
	if got := append(agIDs(first), agIDs(last)...); len(first.Items)%3 != 0 || !slices.Equal(got, want) {
		t.Fatalf("forward paging split a group or had incomplete coverage: %d items, %v", len(first.Items), got)
	}
}

func TestAntigravityLiveTail(t *testing.T) {
	path := agFile(t, agCall(1, 1))
	first := agRead(t, path, adapter.HistoryQuery{})
	if len(first.Items) != 1 || first.Items[0].Tool == nil || first.Items[0].Tool.Status != "running" {
		t.Fatalf("first page: %+v", first)
	}
	agAppend(t, path, strings.TrimSuffix(agResult, "\n"))
	partial := agRead(t, path, adapter.HistoryQuery{After: first.Newer})
	if len(partial.Items) != 1 || partial.Items[0].Tool == nil || partial.Items[0].Tool.Status != "running" || partial.Newer != first.Newer {
		t.Fatalf("unfinished result was consumed: %+v", partial)
	}
	agAppend(t, path, "\n")
	next := agRead(t, path, adapter.HistoryQuery{After: first.Newer})
	if len(next.Items) != 1 || next.Items[0].ID != first.Items[0].ID || next.Items[0].Tool == nil ||
		next.Items[0].Tool.Status != "done" || next.Items[0].Tool.Output != "[output]" {
		t.Fatalf("updated page: %+v", next)
	}
	idle := agRead(t, path, adapter.HistoryQuery{After: next.Newer})
	if len(idle.Items) != 0 || idle.Newer != next.Newer {
		t.Fatalf("closed group replayed: %+v", idle)
	}
}

func TestAntigravityRewrittenHistory(t *testing.T) {
	for _, tc := range []struct {
		name      string
		initial   string
		rewritten string
	}{
		{"past end", strings.Repeat(agCall(1, 1)+agResult, 2), agCall(2, 1) + agResult},
		{"inside line", agCall(1, 1) + agResult, agCall(2, 9)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := agFile(t, tc.initial)
			p := agRead(t, path, adapter.HistoryQuery{})
			if err := os.WriteFile(path, []byte(tc.rewritten), 0600); err != nil {
				t.Fatal(err)
			}
			got := agRead(t, path, adapter.HistoryQuery{After: p.Newer})
			want := agRead(t, path, adapter.HistoryQuery{})
			if !got.Replaced || len(got.Items) == 0 || !slices.Equal(agIDs(got), agIDs(want)) || got.Newer != want.Newer {
				t.Fatalf("got %+v, want renewed newest page %+v", got, want)
			}
		})
	}
}

func TestAntigravityOversizedItemGroupResumesByIndex(t *testing.T) {
	// With 4 KiB of displayed output per tool, this exceeds 192 KiB
	// before it reaches 100 items.
	const count = 70
	result := fmt.Sprintf("{\"type\":\"GENERIC\",\"status\":\"OTHER\",\"content\":%q}\n", strings.Repeat("é", 2500))
	path := agFile(t, agCall(2, count)+strings.Repeat(result, count))
	for _, forward := range []bool{false, true} {
		q := adapter.HistoryQuery{}
		if forward {
			q.After = cursor(agSubject, 0)
		}
		first := agRead(t, path, q)
		if len(first.Items) >= count || len(first.Items) == 0 {
			t.Fatalf("page did not split by size: %d items", len(first.Items))
		}
		nextCursor := first.Older
		if forward {
			nextCursor = first.Newer
		}
		pos, _, err := readPosition(agSubject, adapter.HistoryQuery{Before: nextCursor}, true)
		if err != nil || pos.Offset != 0 || pos.Index == nil {
			t.Fatalf("want an indexed cursor at the call row, got %+v, %v", pos, err)
		}
		if forward {
			q = adapter.HistoryQuery{After: nextCursor}
		} else {
			q = adapter.HistoryQuery{Before: nextCursor}
		}
		second := agRead(t, path, q)
		for _, p := range []adapter.HistoryPage{first, second} {
			if !fits(p.Items) {
				t.Fatal("page exceeds output budget")
			}
			for _, item := range p.Items {
				tool := item.Tool
				if tool == nil || tool.Status != "done" || len(tool.Output) != 4<<10 || tool.OutputBytes != 5000 {
					t.Fatalf("tool result missing or cut incorrectly: %s", item.ID)
				}
			}
		}
		if !forward {
			first, second = second, first
		}
		ids := append(agIDs(first), agIDs(second)...)
		if len(ids) != count {
			t.Fatalf("got %d items, want %d", len(ids), count)
		}
		for i, id := range ids {
			if id != fmt.Sprintf("s2:%d", i) {
				t.Fatalf("item %d: %s", i, id)
			}
		}
	}
}

func TestAntigravityUnrelatedRowsEndGroup(t *testing.T) {
	for _, row := range []string{
		`{"type":"SYSTEM_MESSAGE"}`, `{"type":"unknown"}`, `{"status":"DONE"}`, `[{"type":"GENERIC"}]`, "{",
	} {
		path := agFile(t, agCall(1, 1)+row+"\n"+agResult+agCall(4, 1)+agResult)
		for _, q := range []adapter.HistoryQuery{{}, {After: cursor(agSubject, 0)}} {
			p := agRead(t, path, q)
			if len(p.Items) != 2 || p.Items[0].Tool == nil || p.Items[1].Tool == nil ||
				p.Items[0].Tool.Status != "running" || p.Items[1].Tool.Status != "done" {
				t.Fatalf("paired through intervening line %q: %+v", row, p)
			}
		}
	}
}

func TestAntigravityOversizedRawGroupIsOneGap(t *testing.T) {
	// Individual lines fit the 8 MiB raw budget.
	result := fmt.Sprintf("{\"type\":\"GENERIC\",\"content\":%q}\n", strings.Repeat("x", 3<<20))
	data := agCall(12, 3) + strings.Repeat(result, 3)
	path := agFile(t, data)
	for _, q := range []adapter.HistoryQuery{{}, {After: cursor(agSubject, 0)}} {
		var stats ReadStats
		p, err := ReadJSONL(WithReadStats(context.Background(), &stats), path, antigravityApp, agSubject, q)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Items) != 1 || p.Items[0].ID != "s12" || p.Items[0].Kind != "gap" ||
			p.Items[0].Text != "Part of the conversation was too large to show (9.0 MB)." {
			t.Fatalf("oversized group: %+v", p)
		}
		if stats.LineBytesKept > scanBudget || stats.BytesRead > boundaryBudget {
			t.Fatalf("read exceeded a bound: %+v", stats)
		}
		p = agRead(t, path, adapter.HistoryQuery{After: p.Newer})
		if len(p.Items) != 0 {
			t.Fatalf("oversized group replayed after completion: %+v", p)
		}
	}
}

func TestAntigravityRawGroupContinuesBoundaryScan(t *testing.T) {
	const results = 17
	before := agPrompt(20)
	path := agFile(t, before+agCall(21, results))
	result := `{"type":"GENERIC","content":"` + strings.Repeat("x", 4<<20) + "\"}\n"
	for range results {
		agAppend(t, path, result)
	}

	groupEnd := int64(len(before) + len(agCall(21, results)) + results*len(result))
	agAppend(t, path, agPrompt(40)+agPrompt(41))

	for _, forward := range []bool{false, true} {
		read := func(q adapter.HistoryQuery) adapter.HistoryPage {
			t.Helper()
			var stats ReadStats
			p, err := ReadJSONL(WithReadStats(context.Background(), &stats), path, antigravityApp, agSubject, q)
			if err != nil {
				t.Fatal(err)
			}
			if stats.BytesRead > boundaryBudget || stats.LineBytesKept > scanBudget {
				t.Fatalf("read exceeded a bound: %+v", stats)
			}
			return p
		}
		q := adapter.HistoryQuery{Before: cursor(agSubject, groupEnd)}
		if forward {
			q = adapter.HistoryQuery{After: cursor(agSubject, int64(len(before)))}
		}
		first := read(q)
		if len(first.Items) != 0 {
			t.Fatalf("returned items before the group size was known: %+v", first)
		}
		q = adapter.HistoryQuery{Before: first.Older}
		if forward {
			q = adapter.HistoryQuery{After: first.Newer}
		}
		resumed := read(q)
		if len(resumed.Items) != 1 || resumed.Items[0].ID != "s21" || resumed.Items[0].Kind != "gap" ||
			resumed.Items[0].Text != "Part of the conversation was too large to show (68.0 MB)." {
			t.Fatalf("resumed group: %+v", resumed)
		}

		position, _, err := readPosition(agSubject, q, true)
		if err != nil || !position.scanningGroup() {
			t.Fatalf("expected a group scan cursor: %+v, %v", position, err)
		}
		// Erase the newline at the origin only. The scan offset stays at a
		// line start and both positions are still within the file.
		agOverwriteByte(t, path, position.Origin-1, ' ')
		replaced := read(q)
		newest := read(adapter.HistoryQuery{})
		agOverwriteByte(t, path, position.Origin-1, '\n')
		if !replaced.Replaced || !slices.Equal(agIDs(replaced), agIDs(newest)) ||
			replaced.Newer != newest.Newer || replaced.Older != newest.Older {
			t.Fatalf("group scan after rewrite: %+v, want newest page %+v", replaced, newest)
		}
	}
}

func TestAntigravityConcurrentReads(t *testing.T) {
	path := agFile(t, agCall(1, 2)+agResult+agCall(3, 1)+agResult)
	for i := range 4 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			p := agRead(t, path, adapter.HistoryQuery{})
			if got := agIDs(p); !slices.Equal(got, []string{"s1:0", "s1:1", "s3:0"}) {
				t.Fatalf("got IDs %v", got)
			}
		})
	}
}

func agPrompt(step int) string {
	return fmt.Sprintf("{\"type\":\"USER_INPUT\",\"step_index\":%d,\"content\":\"prompt\"}\n", step)
}

func agOverwriteByte(t *testing.T, path string, offset int64, value byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.WriteAt([]byte{value}, offset)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if writeErr != nil {
		t.Fatal(writeErr)
	}
}

func TestAntigravityLongLineContinuesBoundaryScan(t *testing.T) {
	before := agPrompt(1)
	path := agFile(t, before+`{"type":"GENERIC","content":"`)
	const lineMiB = 70
	chunk := strings.Repeat("x", 1<<20)
	for range lineMiB {
		agAppend(t, path, chunk)
	}
	agAppend(t, path, "\"}\n"+agPrompt(3))

	for _, direction := range []string{"after", "before"} {
		t.Run(direction, func(t *testing.T) {
			var q adapter.HistoryQuery
			switch direction {
			case "after":
				start := agRead(t, path, adapter.HistoryQuery{After: cursor(agSubject, int64(len(before)))})
				q.After = start.Newer
			case "before":
				start := agRead(t, path, adapter.HistoryQuery{})
				q.Before = start.Older
			}
			pos, _, err := readPosition(agSubject, q, true)
			if err != nil || (pos.Scan != "a" && pos.Scan != "b") || pos.Offset == pos.Origin {
				t.Fatalf("expected an in-line continuation: %+v, %v", pos, err)
			}
			continued := agRead(t, path, q)
			if continued.Replaced || len(continued.Items) != 1 || continued.Items[0].Kind != "gap" ||
				continued.Items[0].Text != "Part of the conversation was too large to show (70.0 MB)." {
				t.Fatalf("long-line continuation: %+v", continued)
			}

			q = adapter.HistoryQuery{After: continued.Newer}
			want := "s3"
			if direction == "before" {
				q = adapter.HistoryQuery{Before: continued.Older}
				want = "s1"
			}
			next := agRead(t, path, q)
			if next.Replaced || !slices.Equal(agIDs(next), []string{want}) {
				t.Fatalf("expected to continue past the gap to %s: %+v", want, next)
			}
		})
	}
}

func TestAntigravityToolInputCut(t *testing.T) {
	input := strings.Repeat("é", 1200)
	raw := fmt.Sprintf(`{"type":"PLANNER_RESPONSE","step_index":7,"tool_calls":[{"name":"test_tool","args":{ "text": %q }}]}`, input)
	path := agFile(t, raw+"\n")
	page := agRead(t, path, adapter.HistoryQuery{})
	if len(page.Items) != 1 || page.Items[0].Tool == nil {
		t.Fatalf("expected one tool call: %+v", page)
	}
	tool := page.Items[0].Tool
	want := `{"text":"` + strings.Repeat("é", 1019)
	fullSize := len(`{"text":""}`) + len(input)
	if tool.Input != want || tool.InputBytes != fullSize {
		t.Fatalf("input displayed %d bytes (want %d), full size %d (want %d)",
			len(tool.Input), len(want), tool.InputBytes, fullSize)
	}
}
