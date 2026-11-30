package storage

import (
	"database/sql"
	"testing"
)

// AT-368: migration 0053 adds the picture family and gives every member that
// already chose a picture the thumbs family, so it looks as it does today.
func TestMemberAvatarFamilyMigrationKeepsChosenPictures(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(`CREATE TABLE members(member_id TEXT PRIMARY KEY, avatar_seed TEXT);
 INSERT INTO members VALUES('chosen','fox'),('plain',NULL)`); err != nil {
		t.Fatal(err)
	}
	raw, err := embeddedMigrations.ReadFile("migrations/0053_member_avatar_family.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(raw)); err != nil {
		t.Fatal(err)
	}
	family := func(id string) (value sql.NullString, seed sql.NullString) {
		if err := db.QueryRow(`SELECT avatar_family, avatar_seed FROM members WHERE member_id=?`, id).Scan(&value, &seed); err != nil {
			t.Fatal(err)
		}
		return
	}
	if f, s := family("chosen"); f.String != "thumbs" || s.String != "fox" {
		t.Fatalf("chosen = %v %v", f, s)
	}
	if f, _ := family("plain"); f.Valid {
		t.Fatalf("plain family = %v", f)
	}
	for _, bad := range []string{"Robots", "a b", "", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"} {
		if _, err = db.Exec(`UPDATE members SET avatar_family=? WHERE member_id='plain'`, bad); err == nil {
			t.Fatalf("family %q accepted", bad)
		}
	}
	if _, err = db.Exec(`UPDATE members SET avatar_family='pixel-2' WHERE member_id='plain'`); err != nil {
		t.Fatal(err)
	}
}

// AT-368 A-1: a room at 0052 with one member that chose a picture and one that
// did not, opened by the current build.
func TestMemberAvatarFamilyMigrationOnARoomAt0052(t *testing.T) {
	path := privateDBPath(t)
	old := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 52))
	db := old.DB()
	insertAgentMember(t, db, testMemberA, "chosen")
	insertAgentMember(t, db, testMemberB, "plain")
	mustExec(t, db, `UPDATE members SET avatar_seed='fox' WHERE member_id=?`, testMemberA)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	current, err := OpenWithOptions(testProjectA, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	db = current.DB()
	assertSingleInt(t, db, `SELECT count(*) FROM schema_migrations`, 53)
	assertSingleText(t, db, `SELECT avatar_family||'/'||avatar_seed FROM members WHERE member_id='`+testMemberA+`'`, "thumbs/fox")
	assertSingleInt(t, db, `SELECT count(*) FROM members WHERE member_id='`+testMemberB+`' AND avatar_family IS NULL AND avatar_seed IS NULL`, 1)
}
