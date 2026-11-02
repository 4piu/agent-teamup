//go:build acceptance && p6one

package followup

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// BK-T1 (contract BK, BK-1): a real backup holds the workers. The real
// session-manager host runs with its Claude adapter (`claude` replaced by
// fake-claude, no model), one managed worker is created through the room API,
// and `teamup backup --to <dir>` must carry that host's store: the file is
// there under the service's own name, passes integrity_check, and its
// workers table has the member's row. Fails at the base: the backup copies
// the room database, attachments and config but never data/host/.
func TestBKT1BackupHoldsTheHostStoreAndItsWorker(t *testing.T) {
	h := newP6RealHost(t)
	c := h.create("bk-worker", "sonnet", "medium")
	if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second); cmd.State != "done" {
		t.Fatalf("the create ends done: %+v", cmd)
	}
	h.waitState(c.MemberID, "running", 30*time.Second)

	live, err := filepath.Glob(filepath.Join(h.f.teamup(), "data", "host", "*.sqlite3"))
	if err != nil || len(live) != 1 {
		t.Fatalf("precondition: the running host keeps exactly one store under data/host: %v (err %v)", live, err)
	}
	storeName := filepath.Base(live[0])
	// The oracle must be reachable: the running host's own store already
	// holds the member's row, so a missing row in the copy is the backup's.
	if n := workerRows(t, live[0], c.MemberID); n != 1 {
		t.Fatalf("precondition: the live host store has %d rows for %s, want 1", n, c.MemberID)
	}

	target := filepath.Join(h.f.root, "backup-out")
	out, errOut, code := h.f.run("backup", "--to", target)
	if code != 0 {
		t.Fatalf("teamup backup --to exited %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}

	copied := filepath.Join(target, "data", "host", storeName)
	if info, err := os.Stat(copied); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("the backup holds data/host/%s: %v (backup dir lists: %s)", storeName, err, listTree(target))
	}
	db, err := sql.Open("sqlite", "file:"+copied+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var integrity string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity_check of the copied store = %q (err %v), want ok", integrity, err)
	}
	var rows int
	if err := db.QueryRow("SELECT COUNT(*) FROM workers WHERE member_id = ?", c.MemberID).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("the copied store's workers table has %d rows for %s (err %v), want 1", rows, c.MemberID, err)
	}
}

func workerRows(t *testing.T, path, member string) int {
	t.Helper()
	// The host writes concurrently; wait briefly for its lock without retrying
	// the backup or relaxing the row-count precondition. Apply per connection.
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM workers WHERE member_id = ?", member).Scan(&n); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return n
}

func listTree(root string) string {
	var names []string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, path)
			names = append(names, rel)
		}
		return nil
	})
	return strings.Join(names, ", ")
}
