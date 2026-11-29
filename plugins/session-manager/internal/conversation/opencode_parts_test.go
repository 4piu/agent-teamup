package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func partsDB(t *testing.T, withParts bool) (string, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "opencode.db")
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	q := `CREATE TABLE session_message(id TEXT,session_id TEXT,seq INTEGER,type TEXT,data TEXT)`
	if withParts {
		q += `; CREATE TABLE session_part(message_id TEXT NOT NULL,session_id TEXT NOT NULL,ordinal INTEGER NOT NULL,type TEXT NOT NULL,call_id TEXT,time_created INTEGER NOT NULL,time_updated INTEGER NOT NULL,data TEXT NOT NULL,PRIMARY KEY(message_id,ordinal))`
	}
	if _, e = db.Exec(q); e != nil {
		t.Fatal(e)
	}
	return path, db
}

func addRow(t *testing.T, db *sql.DB, id string, seq int, kind, data string) {
	t.Helper()
	if _, e := db.Exec(`INSERT INTO session_message VALUES(?,?,?,?,?)`, id, "s", seq, kind, data); e != nil {
		t.Fatal(e)
	}
}

func addPart(t *testing.T, db *sql.DB, msg string, ordinal int, data string) {
	t.Helper()
	if _, e := db.Exec(`INSERT INTO session_part VALUES(?,?,?,?,NULL,0,0,?)`, msg, "s", ordinal, "x", data); e != nil {
		t.Fatal(e)
	}
}

func TestOpenCodePartsFillAnEmptyAssistantRow(t *testing.T) { // U-1: OC-1, OC-2
	path, db := partsDB(t, true)
	addRow(t, db, "u1", 1, "user", `{"time":{"created":1000},"text":"mail"}`)
	addRow(t, db, "a1", 2, "assistant", `{"time":{"created":2000},"content":[]}`)
	addPart(t, db, "a1", 5, `{"type":"text","text":"the reply"}`)
	addPart(t, db, "a1", 0, `{"type":"reasoning","text":"thinking"}`)
	addPart(t, db, "a1", 2, `{"type":"tool","id":"call_1","name":"execute","state":{"status":"completed","input":{"code":"send"},"content":[{"type":"text","text":"sent"}]}}`)
	addRow(t, db, "a2", 3, "assistant", `{"time":{"created":3000},"content":[{"type":"text","text":"inline"}]}`)
	addPart(t, db, "a2", 0, `{"type":"text","text":"stray"}`)
	p, e := ReadOpenCode(context.Background(), path, "s", adapter.HistoryQuery{})
	if e != nil {
		t.Fatal(e)
	}
	var got []string
	for _, it := range p.Items {
		switch {
		case it.Tool != nil:
			got = append(got, fmt.Sprintf("%s tool %s %s %s", it.ID, it.Tool.Name, it.Tool.Status, it.Tool.Output))
		default:
			got = append(got, fmt.Sprintf("%s %s %s", it.ID, it.Kind, it.Text))
		}
	}
	want := []string{
		"u1 prompt mail",
		"call_1 tool execute done sent",
		"a1:5 reply the reply",
		"a2:0 reply inline",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestOpenCodeWithoutPartTableReadsAsBefore(t *testing.T) { // U-2: OC-3
	path, db := partsDB(t, false)
	addRow(t, db, "a1", 1, "assistant", `{"content":[{"type":"text","text":"inline"}]}`)
	addRow(t, db, "a2", 2, "assistant", `{"content":[]}`)
	p, e := ReadOpenCode(context.Background(), path, "s", adapter.HistoryQuery{})
	if e != nil || len(p.Items) != 1 || p.Items[0].Text != "inline" {
		t.Fatalf("%+v %v", p, e)
	}
}

func TestOpenCodePartsPageWithTheirRowWithStableIDs(t *testing.T) { // U-2: OC-2
	path, db := partsDB(t, true)
	for r := 1; r <= 3; r++ {
		id := fmt.Sprint("row", r)
		addRow(t, db, id, r, "assistant", `{"content":[]}`)
		for n := 0; n < 50; n++ {
			raw, _ := json.Marshal(map[string]string{"type": "text", "text": fmt.Sprint(r, "-", n)})
			addPart(t, db, id, n, string(raw))
		}
	}
	read := func() ([]string, []string) {
		var first, second []string
		p, e := ReadOpenCode(context.Background(), path, "s", adapter.HistoryQuery{})
		if e != nil || p.Older == "" {
			t.Fatalf("first page: %v older=%q", e, p.Older)
		}
		for _, it := range p.Items {
			first = append(first, it.ID)
		}
		p, e = ReadOpenCode(context.Background(), path, "s", adapter.HistoryQuery{Before: p.Older})
		if e != nil {
			t.Fatal(e)
		}
		for _, it := range p.Items {
			second = append(second, it.ID)
		}
		return first, second
	}
	f1, s1 := read()
	f2, s2 := read()
	if len(f1) != 100 || f1[0] != "row2:0" || f1[99] != "row3:49" || len(s1) != 50 || s1[0] != "row1:0" || s1[49] != "row1:49" {
		t.Fatalf("pages %d %v..%v / %d", len(f1), f1[0], f1[len(f1)-1], len(s1))
	}
	if fmt.Sprint(f1, s1) != fmt.Sprint(f2, s2) {
		t.Fatal("IDs changed across two reads")
	}
}

func TestOpenCodeOversizedPartShowsTheGapItem(t *testing.T) { // U-1: OC-2
	path, db := partsDB(t, true)
	addRow(t, db, "a3", 4, "assistant", `{"time":{"created":4000}}`)
	addPart(t, db, "a3", 0, `{"type":"text","text":"`+strings.Repeat("x", 8<<20)+`"}`)
	addPart(t, db, "a3", 1, `{"type":"text","text":"kept"}`)
	p, e := ReadOpenCode(context.Background(), path, "s", adapter.HistoryQuery{})
	if e != nil || len(p.Items) != 1 || p.Items[0].Kind != "gap" || !strings.HasPrefix(p.Items[0].Text, "Part of the conversation was too large to show (8.0 MB)") {
		t.Fatalf("%+v %v", p.Items, e)
	}
}

func TestOpenCodePartsOverTheReadBudgetShowOneGapItem(t *testing.T) { // U-2: OC-2
	path, db := partsDB(t, true)
	addRow(t, db, "a1", 1, "assistant", `{"content":[]}`)
	for n := 0; n < 3; n++ { // each part is under 8 MiB, the three together are over
		addPart(t, db, "a1", n, `{"type":"text","text":"`+strings.Repeat("x", 3<<20)+`"}`)
	}
	p, e := ReadOpenCode(context.Background(), path, "s", adapter.HistoryQuery{})
	if e != nil || len(p.Items) != 1 || p.Items[0].Kind != "gap" || !strings.Contains(p.Items[0].Text, "too large to show (9.0 MB)") {
		t.Fatalf("%+v %v", p.Items, e)
	}
}

func TestOpenCodePartQueryErrorFailsThePage(t *testing.T) { // U-2: OC-3
	path, db := partsDB(t, false)
	if _, e := db.Exec(`CREATE TABLE session_part(message_id TEXT, data TEXT)`); e != nil { // no ordinal column
		t.Fatal(e)
	}
	addRow(t, db, "a1", 1, "assistant", `{"content":[]}`)
	if _, e := ReadOpenCode(context.Background(), path, "s", adapter.HistoryQuery{}); e == nil {
		t.Fatal("a failing part query did not fail the page")
	}
}
