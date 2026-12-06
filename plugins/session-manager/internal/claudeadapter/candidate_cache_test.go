package claudeadapter

import (
	"context"
	"fmt"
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
		if e := os.WriteFile(p, []byte(fmt.Sprintf(`{"cwd":%q,"type":"user","message":{"content":%q}}`+"\n", dir, title)), 0600); e != nil {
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

func TestCandidatesCacheDropsOutsideNewest200(t *testing.T) {
	dir := t.TempDir()
	project := filepath.Join(dir, "projects", "p")
	if e := os.MkdirAll(project, 0700); e != nil {
		t.Fatal(e)
	}
	a := &Adapter{ConfigDir: dir}
	stamp := time.Now()
	old := ""
	for i := 0; i < 201; i++ {
		p := filepath.Join(project, fmt.Sprintf("%08x-1234-4234-8234-123456789abc.jsonl", i))
		if e := os.WriteFile(p, []byte(fmt.Sprintf(`{"cwd":%q}`+"\n", dir)), 0600); e != nil {
			t.Fatal(e)
		}
		mtime := stamp.Add(time.Duration(i) * time.Second)
		if e := os.Chtimes(p, mtime, mtime); e != nil {
			t.Fatal(e)
		}
		if i == 0 {
			old = p
		}
	}
	rows, e := a.Candidates(context.Background())
	if e != nil || len(rows) != 200 {
		t.Fatal(len(rows), e)
	}
	if _, ok := a.candidateCache.entries[old]; ok {
		t.Fatal("oldest file cached outside selection")
	}
	// Promote the previously excluded file and evict the next oldest.
	newest := stamp.Add(202 * time.Second)
	if e := os.Chtimes(old, newest, newest); e != nil {
		t.Fatal(e)
	}
	rows, e = a.Candidates(context.Background())
	if e != nil || len(rows) != 200 || len(a.candidateCache.entries) != 200 {
		t.Fatal(len(rows), len(a.candidateCache.entries), e)
	}
	if _, ok := a.candidateCache.entries[old]; !ok {
		t.Fatal("promoted file missing")
	}
}
