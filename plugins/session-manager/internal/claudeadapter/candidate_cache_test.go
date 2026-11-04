package claudeadapter

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCandidatesCacheFileIdentity(t *testing.T) {
	dir := t.TempDir()
	project := filepath.Join(dir, "projects", "p")
	if e := os.MkdirAll(project, 0700); e != nil {
		t.Fatal(e)
	}
	p := filepath.Join(project, "12345678-1234-4234-8234-123456789abc.jsonl")
	write := func(title string) {
		t.Helper()
		if e := os.WriteFile(p, []byte("{\"cwd\":\"/project\",\"type\":\"user\",\"message\":{\"content\":\""+title+"\"}}\n"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	a := &Adapter{ConfigDir: dir}
	check := func(want string) {
		t.Helper()
		rows, e := a.Candidates(context.Background())
		if e != nil || len(rows) != 1 || rows[0].Title != want {
			t.Fatalf("rows=%v err=%v want=%q", rows, e, want)
		}
	}
	write("one")
	info, e := os.Stat(p)
	if e != nil {
		t.Fatal(e)
	}
	check("one")
	write("two")
	if e := os.Chtimes(p, info.ModTime(), info.ModTime()); e != nil {
		t.Fatal(e)
	}
	check("one")
	changed := info.ModTime().Add(time.Second)
	if e := os.Chtimes(p, changed, changed); e != nil {
		t.Fatal(e)
	}
	check("two")
	write("longer")
	if e := os.Chtimes(p, changed, changed); e != nil {
		t.Fatal(e)
	}
	check("longer")
	if e := os.Remove(p); e != nil {
		t.Fatal(e)
	}
	rows, e := a.Candidates(context.Background())
	if e != nil || len(rows) != 0 {
		t.Fatal(rows, e)
	}
	write("return")
	if e := os.Chtimes(p, changed, changed); e != nil {
		t.Fatal(e)
	}
	check("return")
}
