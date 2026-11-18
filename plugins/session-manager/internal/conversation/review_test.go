package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestReviewScanCursorDirectionRoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	prompt := func(id string) string {
		return fmt.Sprintf("{\"type\":\"user.message\",\"id\":%q,\"data\":{\"content\":%q}}\n", id, id)
	}
	before, after := prompt("before"), prompt("after")
	f.WriteString(before)
	for i := 0; i < 70; i++ {
		if _, err = f.WriteString(strings.Repeat("x", 1<<20)); err != nil {
			t.Fatal(err)
		}
	}
	f.WriteString("\n" + after)
	f.Close()
	for _, direction := range []string{"after-then-before", "before-then-after"} {
		t.Run(direction, func(t *testing.T) {
			read := func(q adapter.HistoryQuery) adapter.HistoryPage {
				t.Helper()
				p, e := ReadJSONL(context.Background(), path, "copilot", "s", q)
				if e != nil {
					t.Fatal(e)
				}
				return p
			}
			if direction == "after-then-before" {
				first := read(adapter.HistoryQuery{After: cursor("s", int64(len(before)))})
				continued := read(adapter.HistoryQuery{After: first.Newer})
				if continued.Older == "" {
					t.Fatal("missing gap start cursor")
				}
				prior := read(adapter.HistoryQuery{Before: continued.Older})
				if len(prior.Items) != 1 || prior.Items[0].ID != "before" {
					t.Fatalf("before gap: %+v", prior)
				}
			} else {
				first := read(adapter.HistoryQuery{})
				continued := read(adapter.HistoryQuery{Before: first.Older})
				next := read(adapter.HistoryQuery{After: continued.Newer})
				if len(next.Items) != 1 || next.Items[0].ID != "after" {
					t.Fatalf("after gap: %+v", next)
				}
			}
		})
	}
}

func TestReviewUTF8AndToolCuts(t *testing.T) {
	text := "x" + strings.Repeat("é", 5000)
	item := TextItem("q", "reply", text)
	if !utf8.ValidString(item.Text) || len(item.Text) != 8191 || item.TextBytes != len(text) {
		t.Fatalf("text cut bytes=%d full=%d valid=%v", len(item.Text), item.TextBytes, utf8.ValidString(item.Text))
	}
	input, _ := json.Marshal(map[string]string{"command": text})
	call := toolItem("tool", "claude", "Bash", input)
	output, _ := json.Marshal(text)
	result := resultItem("tool", output, false)
	if len(call.Tool.Input) != 2047 || !utf8.ValidString(call.Tool.Input) || call.Tool.InputBytes != len(input) {
		t.Fatalf("input cut: %+v", call.Tool)
	}
	if len(result.Tool.Output) != 4095 || !utf8.ValidString(result.Tool.Output) || result.Tool.OutputBytes != len(text) {
		t.Fatalf("output cut: %+v", result.Tool)
	}
}

func TestReviewPageJSONAndKeptLineBudgets(t *testing.T) {
	for _, direction := range []string{"before", "after"} {
		t.Run(direction, func(t *testing.T) {
			t.Run("json", func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "history.jsonl")
				f, _ := os.Create(path)
				for i := 0; i < 40; i++ {
					raw, _ := json.Marshal(map[string]any{"type": "user.message", "id": fmt.Sprint(i), "data": map[string]string{"content": strings.Repeat("x", 8192)}})
					f.Write(append(raw, '\n'))
				}
				f.Close()
				q := adapter.HistoryQuery{}
				if direction == "after" {
					q.After = cursor("s", 0)
				}
				p, e := ReadJSONL(context.Background(), path, "copilot", "s", q)
				if e != nil {
					t.Fatal(e)
				}
				raw, _ := json.Marshal(p.Items)
				if len(raw) > 192*1024 || len(p.Items) == 0 || len(p.Items) >= 40 {
					t.Fatalf("items=%d json=%d", len(p.Items), len(raw))
				}
			})
			for _, lineBytes := range []int{1 << 20, 3 << 19} {
				t.Run(fmt.Sprintf("kept-%d", lineBytes), func(t *testing.T) {
					path := filepath.Join(t.TempDir(), "history.jsonl")
					f, _ := os.Create(path)
					for i := 0; i < 10; i++ {
						raw := fmt.Sprintf(`{"type":"user.message","id":"%d","data":{"content":"small"},"padding":"`, i)
						f.WriteString(raw + strings.Repeat("x", lineBytes-len(raw)-3) + "\"}\n")
					}
					f.Close()
					q := adapter.HistoryQuery{}
					if direction == "after" {
						q.After = cursor("s", 0)
					}
					var stats ReadStats
					p, e := ReadJSONL(WithReadStats(context.Background(), &stats), path, "copilot", "s", q)
					if e != nil {
						t.Fatal(e)
					}
					// 1.5 MiB lines must stop before the sixth would cross 8 MiB.
					if len(p.Items) != (8*1024*1024)/lineBytes || stats.LineBytesKept > 8*1024*1024 {
						t.Fatalf("items=%d stats=%+v", len(p.Items), stats)
					}
					// With exact 1 MiB lines, the immediate stop avoids reading a ninth.
					if lineBytes == 1<<20 && stats.BytesRead > 8*1024*1024+64*1024 {
						t.Fatalf("unnecessary line read: %+v", stats)
					}
				})
			}
		})
	}
}

func TestReviewClaudeMergeFailureAndWrapper(t *testing.T) {
	call := parseRecord("claude", []byte(`{"type":"assistant","uuid":"a","message":{"content":[{"type":"tool_use","id":"tool","name":"Bash","input":{"command":"false"}}]}}`), 0)
	result := parseRecord("claude", []byte(`{"type":"user","uuid":"u","message":{"content":[{"type":"tool_result","tool_use_id":"tool","is_error":true,"content":"failed output"}]}}`), 200)
	got := mergeItems(append(call, result...))
	if len(got) != 1 || got[0].Tool.Name != "Bash" || got[0].Tool.Summary != "false" || got[0].Tool.Input != `{"command":"false"}` || got[0].Tool.Status != "failed" || got[0].Tool.Output != "failed output" {
		t.Fatalf("merged=%+v", got[0].Tool)
	}
	for _, content := range []any{"<command-name>/help</command-name>", []map[string]string{{"type": "text", "text": "<command-name>/help</command-name>"}}} {
		raw, _ := json.Marshal(map[string]any{"type": "user", "uuid": "wrapper", "message": map[string]any{"content": content}})
		if got := parseRecord("claude", raw, 0); len(got) != 0 {
			t.Fatalf("wrapper shown: %+v", got)
		}
	}
}

func TestReviewActivityCommandAndNativeNameBounds(t *testing.T) {
	name := strings.Repeat("名", 200)
	got := ToolText("claude", name, nil)
	if got != "Using "+strings.Repeat("名", 113)+"…" {
		t.Fatalf("name bound: %q", got)
	}
	raw, _ := json.Marshal(map[string]string{"command": strings.Repeat("名", 100) + "\nsecond line"})
	got = ToolText("claude", "Bash", raw)
	if got != "Running "+strings.Repeat("名", 79)+"…" {
		t.Fatalf("command bound: %q", got)
	}
}

func TestReviewSpecActivityRulings(t *testing.T) {
	o := ActivityObserver{App: "opencode"}
	event := func(kind, id string) (string, bool) {
		raw, _ := json.Marshal(map[string]any{"type": kind, "data": map[string]any{"id": id}})
		return o.Observe(raw)
	}
	if got, ok := event("session.tool.called", "known"); !ok || got != "Using a tool" {
		t.Fatalf("unknown tool %q %v", got, ok)
	}
	for _, kind := range []string{"session.tool.input.started", "session.tool.input.ended", "session.tool.called"} {
		if got, ok := event(kind, "other"); ok && got == "Thinking" {
			t.Fatalf("input is not end: %s", kind)
		}
	}
	if _, ok := event("session.tool.any-end", "unrelated"); ok {
		t.Fatal("unrelated tool ended current tool")
	}
	if got, ok := event("session.tool.any-end", "known"); !ok || got != "Thinking" {
		t.Fatalf("end %q %v", got, ok)
	}
	if _, ok := event("session.tool.any-end", "known"); ok {
		t.Fatal("duplicate end")
	}
	for _, c := range []struct{ cmd, want string }{
		{`["bash","-lc","go test ./..."]`, "go test ./..."},
		{`["/bin/sh","-c","printf hi","argument"]`, "printf hi"},
		{`["git","status","--short"]`, "git status --short"},
	} {
		input := json.RawMessage(`{"command":` + c.cmd + `}`)
		if got := ToolText("codex", "commandExecution", input); got != "Running "+c.want {
			t.Fatalf("array activity %q", got)
		}
		item := codexTool("id", "shell", input)
		if item.Tool.Summary != c.want {
			t.Fatalf("array summary %q", item.Tool.Summary)
		}
		raw := []byte(`{"method":"item/started","params":{"item":{"type":"commandExecution","commandActions":[{"command":` + c.cmd + `}]}}}`)
		codex := ActivityObserver{App: "codex"}
		if got, ok := codex.Observe(raw); !ok || got != "Running "+c.want {
			t.Fatalf("array frame %q %v", got, ok)
		}
	}
}
