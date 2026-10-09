package chat

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestAgentSessionRecordsMemberAuthorityEpoch(t *testing.T) {
	room := newRoomFixture(t)
	db := room.store.DB()

	first := mustAttachAgent(t, room, "epoch-agent")
	if first.Issued.Session.MemberEpoch != 1 {
		t.Fatalf("issued member epoch = %d, want 1", first.Issued.Session.MemberEpoch)
	}
	assertCountArgs(t, db, "SELECT count(*) FROM logical_sessions WHERE session_id = ? AND member_epoch = 1", 1, first.Issued.Session.ID)
	assertCountArgs(t, db, "SELECT count(*) FROM logical_sessions WHERE session_id = ? AND member_epoch IS NULL", 1, room.operator.Session.ID)

	if _, err := room.repo.CloseSession(room.ctx, first.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE members SET authority_epoch = 4 WHERE member_id = ?", first.Member.ID); err != nil {
		t.Fatal(err)
	}
	second := mustAttachAgent(t, room, "epoch-agent")
	if second.Member.ID != first.Member.ID {
		t.Fatalf("reattach created member %s, want %s", second.Member.ID, first.Member.ID)
	}
	if second.Issued.Session.MemberEpoch != 4 {
		t.Fatalf("issued member epoch = %d, want 4", second.Issued.Session.MemberEpoch)
	}
	assertCountArgs(t, db, "SELECT count(*) FROM logical_sessions WHERE session_id = ? AND member_epoch = 4", 1, second.Issued.Session.ID)
}

// TestAuthorityEpochIsInertInP0 pins every production reference to the
// authority epoch. P0 only records the epoch when an agent session is issued;
// no authorization decision may read it until P1 adds the checks and updates
// this allowlist.
func TestAuthorityEpochIsInertInP0(t *testing.T) {
	allowed := map[string]int{
		"internal/chat/sessions.go":   5, // memberEpochForSessionTx and insertLogicalSession
		"internal/session/session.go": 7, // IssueRequest, Session, and Issue's validation and copy
		// P1 W2: dismissal advances the epoch. W3 replaces this guard with the
		// stale-epoch rejection tests at every session site.
		"internal/chat/lifecycle.go": 2,
		// The admission's recorded member_epoch is report-grant scope: returned
		// to the evidence handler, never compared here.
		"internal/evidence/evidence.go": 3,
	}
	pattern := regexp.MustCompile(`authority_epoch|member_epoch|MemberEpoch`)
	root := filepath.Join("..", "..")
	found := map[string]int{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", "build", "third_party", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if count := len(pattern.FindAll(data, -1)); count > 0 {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			found[filepath.ToSlash(rel)] = count
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for file, count := range found {
		if allowed[file] != count {
			t.Errorf("%s references the authority epoch %d times, allowlist has %d: P0 must not decide on it", file, count, allowed[file])
		}
	}
	for file, count := range allowed {
		if found[file] != count {
			t.Errorf("allowlisted %s has %d references, want %d", file, found[file], count)
		}
	}
}
