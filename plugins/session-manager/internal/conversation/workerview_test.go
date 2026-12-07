package conversation

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	_ "modernc.org/sqlite"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecordedActivity(t *testing.T) {
	for _, app := range []string{"claude", "codex", "copilot", "opencode"} {
		t.Run(app, func(t *testing.T) {
			suffix := "-live.jsonl"
			if app == "opencode" {
				suffix = "-live.sse"
			}
			path := "testdata/" + app + suffix
			if app == "claude" {
				path = "testdata/claude-first-live.jsonl"
			}
			if app == "copilot" {
				path = "testdata/copilot-acp-live.jsonl"
			}
			f, e := os.Open(path)
			if e != nil {
				t.Fatal(e)
			}
			defer f.Close()
			observer := ActivityObserver{App: app}
			found := map[string]bool{}
			scan := bufio.NewScanner(f)
			scan.Buffer(nil, 1<<20)
			for scan.Scan() {
				raw := strings.TrimPrefix(scan.Text(), "data: ")
				if app == "claude" && strings.Contains(raw, `"type":"stream_event"`) {
					continue
				}
				if v, ok := observer.Observe([]byte(raw)); ok {
					found[v] = true
				}
			}
			if e := scan.Err(); e != nil {
				t.Fatal(e)
			}
			shell, edit := false, false
			for v := range found {
				shell = shell || strings.HasPrefix(v, "Running ")
				edit = edit || strings.HasPrefix(v, "Editing ")
			}
			if app == "codex" && !found["Running printf NATIVE_FORMAT_NATIVE"] {
				t.Fatalf("native command not extracted: %v", found)
			}
			if !shell || !edit || !found["Writing"] || !found["Thinking"] {
				t.Fatalf("activities: %v", found)
			}
		})
	}
}

func TestRecordedHistory(t *testing.T) {
	for _, app := range []string{"claude", "codex", "copilot"} {
		t.Run(app, func(t *testing.T) {
			page, e := ReadJSONL(context.Background(), "testdata/"+app+"-history-0.jsonl", app, "sample", adapter.HistoryQuery{})
			if e != nil {
				t.Fatal(e)
			}
			kinds := map[string]int{}
			done := 0
			for _, i := range page.Items {
				kinds[i.Kind]++
				if i.Tool != nil && i.Tool.Status == "done" {
					done++
				}
			}
			if kinds["prompt"] == 0 || kinds["reply"] == 0 || done == 0 {
				t.Fatalf("kinds=%v done=%d", kinds, done)
			}
		})
	}
}

func TestJSONLPages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	f, e := os.Create(path)
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 100000; i++ {
		fmt.Fprintf(f, "{\"type\":\"user.message\",\"id\":\"%d\",\"data\":{\"content\":\"hi\"}}\n", i)
	}
	fmt.Fprint(f, "invalid\n{\"type\":\"user.message\",\"id\":\"partial\",\"data\":{\"content\":\"hi\"}}")
	f.Close()
	q := adapter.HistoryQuery{}
	seen := map[string]bool{}
	var newer string
	for {
		p, e := ReadJSONL(context.Background(), path, "copilot", "s", q)
		if e != nil {
			t.Fatal(e)
		}
		if len(p.Items) > 100 {
			t.Fatal("page bound")
		}
		if newer == "" {
			newer = p.Newer
		}
		for _, item := range p.Items {
			if seen[item.ID] {
				t.Fatalf("duplicate %s", item.ID)
			}
			seen[item.ID] = true
		}
		if p.Older == "" {
			break
		}
		q.Before = p.Older
	}
	if len(seen) != 100000 || seen["partial"] {
		t.Fatalf("items=%d partial=%v", len(seen), seen["partial"])
	}
	f, _ = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	fmt.Fprint(f, "\n")
	f.Close()
	p, e := ReadJSONL(context.Background(), path, "copilot", "s", adapter.HistoryQuery{After: newer})
	if e != nil || len(p.Items) != 1 || p.Items[0].ID != "partial" {
		t.Fatalf("after: %+v %v", p, e)
	}
	cut := TextItem("id", "reply", strings.Repeat("é", 5000))
	if len(cut.Text) > 8192 || cut.TextBytes != 10000 {
		t.Fatal("cut", cut)
	}
	p, e = ReadJSONL(context.Background(), path, "copilot", "new", adapter.HistoryQuery{After: newer})
	if e != nil || !p.Replaced {
		t.Fatal("replacement", p, e)
	}
	if _, e = ReadJSONL(context.Background(), path, "copilot", "new", adapter.HistoryQuery{Before: newer}); e == nil {
		t.Fatal("wrong-conversation before accepted")
	}
}

func TestOpenCodeMutableRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.db")
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	_, e = db.Exec(`CREATE TABLE session_message(id TEXT,session_id TEXT,seq INTEGER,type TEXT,data TEXT); INSERT INTO session_message VALUES('m','s',5,'assistant','{"content":[{"type":"text","text":"before"}]}')`)
	if e != nil {
		t.Fatal(e)
	}
	p, e := ReadOpenCode(context.Background(), path, "s", adapter.HistoryQuery{})
	if e != nil {
		t.Fatal(e)
	}
	if len(p.Items) != 1 {
		t.Fatal(p)
	}
	id := p.Items[0].ID
	_, e = db.Exec(`UPDATE session_message SET data='{"content":[{"type":"text","text":"after"}]}'`)
	if e != nil {
		t.Fatal(e)
	}
	p, e = ReadOpenCode(context.Background(), path, "s", adapter.HistoryQuery{After: p.Newer})
	if e != nil || len(p.Items) != 1 || p.Items[0].ID != id || p.Items[0].Text != "after" {
		t.Fatalf("%+v %v", p, e)
	}
}

func TestOpenCodeRecordedRows(t *testing.T) {
	raw, e := os.ReadFile("testdata/opencode-stopped-session.json")
	if e != nil {
		t.Fatal(e)
	}
	var source struct {
		Rows [][]json.RawMessage `json:"rows"`
	}
	if e = json.Unmarshal(raw, &source); e != nil {
		t.Fatal(e)
	}
	count := map[string]int{}
	for _, r := range source.Rows {
		var id, kind, data string
		json.Unmarshal(r[0], &id)
		json.Unmarshal(r[2], &kind)
		json.Unmarshal(r[5], &data)
		for _, i := range ParseOpenCode(id, kind, []byte(data)) {
			count[i.Kind]++
		}
	}
	if count["prompt"] != 1 || count["tool"] != 3 || count["reply"] != 2 {
		t.Fatal(count)
	}
}

func TestOversizedLineGap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	if e := os.WriteFile(path, []byte(strings.Repeat("x", 9<<20)+"\n"), 0600); e != nil {
		t.Fatal(e)
	}
	p, e := ReadJSONL(context.Background(), path, "copilot", "s", adapter.HistoryQuery{})
	if e != nil {
		t.Fatal(e)
	}
	if len(p.Items) != 1 || p.Items[0].Kind != "gap" || p.Items[0].Text != "Part of the conversation was too large to show (9.0 MB)." || p.Older != "" {
		t.Fatalf("%+v", p)
	}
}

func TestResultOnlyAndCodexFilter(t *testing.T) {
	items := parseRecord("codex", []byte(`{"type":"response_item","payload":{"type":"function_call_output","call_id":"call","output":"done"}}`), 100)
	if len(items) != 1 || items[0].ID != "call" || items[0].Tool.Name != "" || items[0].Tool.Status != "done" {
		t.Fatal(items)
	}
	for _, raw := range []string{`{"type":"event_msg","payload":{"type":"agent_message","message":"repeat"}}`, `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>cwd</environment_context>"}]}}`} {
		if got := parseRecord("codex", []byte(raw), 0); len(got) != 0 {
			t.Fatal(got)
		}
	}
	// UUID plus block ordinal distinguishes Claude text blocks regardless of message.id.
	a := parseRecord("claude", []byte(`{"type":"assistant","uuid":"u","message":{"id":"same","content":[{"type":"text","text":"one"},{"type":"text","text":"two"}]}}`), 0)
	if len(a) != 2 || a[0].ID == a[1].ID {
		t.Fatal(a)
	}
}

func TestHugeLineContinuation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	f, e := os.Create(path)
	if e != nil {
		t.Fatal(e)
	}
	chunk := strings.Repeat("x", 1<<20)
	for i := 0; i < 70; i++ {
		if _, e = f.WriteString(chunk); e != nil {
			t.Fatal(e)
		}
	}
	f.WriteString("\n")
	f.Close()
	p, e := ReadJSONL(context.Background(), path, "copilot", "s", adapter.HistoryQuery{})
	if e != nil {
		t.Fatal(e)
	}
	if len(p.Items) != 0 || p.Older == "" {
		t.Fatalf("first backward %+v", p)
	}
	p, e = ReadJSONL(context.Background(), path, "copilot", "s", adapter.HistoryQuery{Before: p.Older})
	if e != nil || len(p.Items) != 1 || p.Items[0].ID != "0" || !strings.Contains(p.Items[0].Text, "70.0 MB") || p.Older != "" {
		t.Fatalf("continued backward %+v %v", p, e)
	}
	p, e = ReadJSONL(context.Background(), path, "copilot", "s", adapter.HistoryQuery{After: cursor("s", 0)})
	if e != nil || len(p.Items) != 1 || p.Items[0].ID != "0" || !strings.Contains(p.Items[0].Text, "over") {
		t.Fatalf("first forward %+v %v", p, e)
	}
	p, e = ReadJSONL(context.Background(), path, "copilot", "s", adapter.HistoryQuery{After: p.Newer})
	if e != nil || len(p.Items) != 1 || p.Items[0].ID != "0" || !strings.Contains(p.Items[0].Text, "70.0 MB") {
		t.Fatalf("continued forward %+v %v", p, e)
	}
}

func TestSingleRecordItemContinuation(t *testing.T) {
	var blocks []map[string]string
	for i := 0; i < 250; i++ {
		blocks = append(blocks, map[string]string{"type": "text", "text": fmt.Sprint(i)})
	}
	raw, _ := json.Marshal(map[string]any{"type": "assistant", "uuid": "one", "message": map[string]any{"content": blocks}})
	path := filepath.Join(t.TempDir(), "history.jsonl")
	os.WriteFile(path, append(raw, '\n'), 0600)
	seen := map[string]bool{}
	q := adapter.HistoryQuery{}
	for n := 0; n < 4; n++ {
		p, e := ReadJSONL(context.Background(), path, "claude", "s", q)
		if e != nil {
			t.Fatal(e)
		}
		for _, i := range p.Items {
			if seen[i.ID] {
				t.Fatal("duplicate", i.ID)
			}
			seen[i.ID] = true
		}
		if p.Older == "" {
			break
		}
		q.Before = p.Older
	}
	if len(seen) != 250 {
		t.Fatalf("backward %d", len(seen))
	}
	seen = map[string]bool{}
	q = adapter.HistoryQuery{After: cursor("s", 0)}
	for n := 0; n < 4; n++ {
		p, e := ReadJSONL(context.Background(), path, "claude", "s", q)
		if e != nil {
			t.Fatal(e)
		}
		for _, i := range p.Items {
			if seen[i.ID] {
				t.Fatal("duplicate", i.ID)
			}
			seen[i.ID] = true
		}
		if len(p.Items) == 0 {
			break
		}
		q.After = p.Newer
	}
	if len(seen) != 250 {
		t.Fatalf("forward %d", len(seen))
	}
}

func TestOpenCodeSingleRowContinuation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.db")
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	_, e = db.Exec(`CREATE TABLE session_message(id TEXT,session_id TEXT,seq INTEGER,type TEXT,data TEXT)`)
	if e != nil {
		t.Fatal(e)
	}
	var blocks []map[string]string
	for i := 0; i < 250; i++ {
		blocks = append(blocks, map[string]string{"type": "text", "text": fmt.Sprint(i)})
	}
	raw, _ := json.Marshal(map[string]any{"content": blocks})
	if _, e = db.Exec(`INSERT INTO session_message VALUES('row','s',4,'assistant',?)`, string(raw)); e != nil {
		t.Fatal(e)
	}
	q := adapter.HistoryQuery{}
	seen := map[string]bool{}
	for n := 0; n < 4; n++ {
		p, e := ReadOpenCode(context.Background(), path, "s", q)
		if e != nil {
			t.Fatal(e)
		}
		for _, i := range p.Items {
			if seen[i.ID] {
				t.Fatal("duplicate", i.ID)
			}
			seen[i.ID] = true
		}
		if p.Older == "" {
			break
		}
		q.Before = p.Older
	}
	if len(seen) != 250 {
		t.Fatalf("backward %d", len(seen))
	}
}

func TestActivityBoundsAndIgnoredCodexItems(t *testing.T) {
	o := ActivityObserver{App: "codex"}
	for _, kind := range []string{"userMessage", "agentMessage", "reasoning"} {
		raw, _ := json.Marshal(map[string]any{"method": "item/started", "params": map[string]any{"item": map[string]any{"type": kind}}})
		if text, ok := o.Observe(raw); ok {
			t.Fatalf("%s: %s", kind, text)
		}
	}
	s := ToolText("claude", "Read", json.RawMessage(`{"file_path":"/a/`+strings.Repeat("名", 200)+`"}`))
	if len([]rune(s)) != 120 || !strings.HasSuffix(s, "…") {
		t.Fatalf("%q", s)
	}
	if got := ToolText("claude", "Edit", nil); got != "Editing files" {
		t.Fatal(got)
	}
}

func TestCodexSavedToolSummaries(t *testing.T) {
	cases := []struct{ name, input, want string }{
		{"exec_command", `"{\"cmd\":\"go test ./...\"}"`, "go test ./..."},
		{"exec", `"await tools.exec_command({cmd: 'go test ./...'})"`, "go test ./..."},
		{"exec", "\"await tools.apply_patch(`*** Begin Patch\\n*** Update File: a/b.go\\n*** End Patch`)\"", "b.go"},
	}
	for _, c := range cases {
		t.Run(c.name+c.want, func(t *testing.T) {
			item := codexTool("call", c.name, json.RawMessage(c.input))
			if item.Tool.Name != c.name || item.Tool.Summary != c.want {
				t.Fatalf("tool=%+v", item.Tool)
			}
		})
	}
}
